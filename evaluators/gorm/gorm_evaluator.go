package gormeval

import (
	"fmt"
	"sort"
	"strings"

	"cel.dev/cel-go/cel"
	"github.com/e-component/cel-queryengine/celext"
	exprpb "google.golang.org/genproto/googleapis/api/expr/v1alpha1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gorm.io/gorm"
)

// SQLDialect controls identifier quoting style when translating CEL ASTs into SQL WHERE clauses.
type SQLDialect string

const (
	DialectMySQL     SQLDialect = "mysql"
	DialectPostgres  SQLDialect = "postgres"
	DialectSQLite    SQLDialect = "sqlite"
	DialectSQLServer SQLDialect = "sqlserver"
	DialectOracle    SQLDialect = "oracle"
)

// ToSnakeCase converts a camelCase or PascalCase identifier to snake_case in a single pass
// without regular expression allocations. Already-lowercase ASCII identifiers return with 0 allocations.
func ToSnakeCase(str string) string {
	n := len(str)
	hasUpper := false
	for i := 0; i < n; i++ {
		if str[i] >= 'A' && str[i] <= 'Z' {
			hasUpper = true
			break
		}
	}
	if !hasUpper {
		return str
	}

	var b strings.Builder
	b.Grow(n + 4)
	for i := 0; i < n; i++ {
		c := str[i]
		if c >= 'A' && c <= 'Z' {
			if i > 0 && str[i-1] != '_' {
				prev := str[i-1]
				prevLowerOrDigit := (prev >= 'a' && prev <= 'z') || (prev >= '0' && prev <= '9')
				nextLower := i+1 < n && str[i+1] >= 'a' && str[i+1] <= 'z'
				if prevLowerOrDigit || nextLower {
					b.WriteByte('_')
				}
			}
			b.WriteByte(c + ('a' - 'A'))
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// SanitizeSQLIdentifier validates and normalizes an SQL column or table-qualified column (`col` or `t.col`).
// It strips optional matching identifier quotes and rejects any expression containing spaces, wildcards,
// functions, comments, or punctuation outside `[a-zA-Z0-9_.]`.
func SanitizeSQLIdentifier(col string) (string, bool) {
	trimmed := strings.TrimSpace(col)
	if trimmed == "" {
		return "", false
	}

	if dot := strings.IndexByte(trimmed, '.'); dot >= 0 {
		left, okL := sanitizeSingleSegment(trimmed[:dot])
		right, okR := sanitizeSingleSegment(trimmed[dot+1:])
		if !okL || !okR {
			return "", false
		}
		return left + "." + right, true
	}

	return sanitizeSingleSegment(trimmed)
}

// IsValidSQLIdentifier reports whether col is a safe single or table-qualified SQL identifier.
func IsValidSQLIdentifier(col string) bool {
	_, ok := SanitizeSQLIdentifier(col)
	return ok
}

func sanitizeSingleSegment(seg string) (string, bool) {
	s := strings.TrimSpace(seg)
	if len(s) >= 2 {
		if (s[0] == '`' && s[len(s)-1] == '`') ||
			(s[0] == '"' && s[len(s)-1] == '"') ||
			(s[0] == '[' && s[len(s)-1] == ']') {
			s = s[1 : len(s)-1]
		}
	}
	if len(s) == 0 || len(s) > 128 {
		return "", false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 0 {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_') {
				return "", false
			}
		} else {
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
				return "", false
			}
		}
	}
	return s, true
}

// GormEvaluator compiles Google CEL filter expressions (AIP-160) and translates them into SQL WHERE clauses for GORM.
type GormEvaluator struct {
	env      *cel.Env
	dialect  SQLDialect
	astCache *celext.ShardedLRUCache[string, *exprpb.Expr]
}

// NewGormEvaluator creates a new GORM CEL evaluator with standard CEL macros and optional custom declarations.
func NewGormEvaluator(declarations ...cel.EnvOption) (*GormEvaluator, error) {
	opts := append([]cel.EnvOption{}, celext.GetCustomCELOptions()...)
	opts = append(opts, declarations...)
	env, err := cel.NewEnv(opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create CEL environment for GORM evaluator: %w", err)
	}

	return &GormEvaluator{
		env:      env,
		dialect:  DialectMySQL,
		astCache: celext.NewStringLRUCache[*exprpb.Expr](celext.DefaultMaxASTCacheEntries),
	}, nil
}

// WithDialect returns a shallow clone of the GormEvaluator sharing the compiled AST cache and CEL environment
// while quoting SQL identifiers for the target SQLDialect (`mysql`, `postgres`, `sqlite`, `sqlserver`).
func (e *GormEvaluator) WithDialect(dialect SQLDialect) *GormEvaluator {
	base := e
	if base == nil || base.env == nil {
		base = DefaultGormEvaluator
	}
	return &GormEvaluator{
		env:      base.env,
		dialect:  dialect,
		astCache: base.astCache,
	}
}

// DefaultGormEvaluator is a pre-initialized agnostic GORM CEL evaluator with standard environment.
var DefaultGormEvaluator, _ = NewGormEvaluator()

// ApplyFilter parses a Google CEL filter expression (AIP-160) using this evaluator's environment and applies it to a GORM query.
func (e *GormEvaluator) ApplyFilter(db *gorm.DB, filter string, fieldMap map[string]string) (*gorm.DB, error) {
	filter = strings.TrimSpace(filter)
	if filter == "" {
		return db, nil
	}
	if len(filter) > celext.MaxExpressionBytes {
		return db, status.Errorf(codes.InvalidArgument, "CEL filter exceeds maximum length (%d bytes)", celext.MaxExpressionBytes)
	}

	evaluator := e
	if evaluator == nil || evaluator.env == nil {
		evaluator = DefaultGormEvaluator
	}

	dialect := evaluator.dialect
	if dialect == "" {
		dialect = DialectMySQL
	}
	if db != nil && db.Dialector != nil && evaluator.dialect == DialectMySQL {
		switch strings.ToLower(db.Dialector.Name()) {
		case "postgres", "pgx":
			dialect = DialectPostgres
		case "sqlserver":
			dialect = DialectSQLServer
		case "sqlite", "sqlite3":
			dialect = DialectSQLite
		case "oracle":
			dialect = DialectOracle
		}
	}

	checkedRoot, err := evaluator.getOrCompileCheckedExpr(filter, fieldMap)
	if err != nil {
		return db, status.Errorf(codes.InvalidArgument, "invalid CEL filter expression %q: %v", filter, err)
	}

	whereClause, args, err := TranslateExprWithDialect(checkedRoot, fieldMap, dialect)
	if err != nil {
		return db, status.Errorf(codes.InvalidArgument, "unsupported CEL filter syntax %q: %v", filter, err)
	}

	if whereClause != "" && db != nil {
		db = db.Where(whereClause, args...)
	}

	return db, nil
}

// CompileAndTranslate parses a CEL filter expression and returns the SQL WHERE clause string and parameter values.
func (e *GormEvaluator) CompileAndTranslate(filter string, fieldMap map[string]string) (string, []any, error) {
	filter = strings.TrimSpace(filter)
	if filter == "" {
		return "", nil, nil
	}
	if len(filter) > celext.MaxExpressionBytes {
		return "", nil, status.Errorf(codes.InvalidArgument, "CEL filter exceeds maximum length (%d bytes)", celext.MaxExpressionBytes)
	}

	evaluator := e
	if evaluator == nil || evaluator.env == nil {
		evaluator = DefaultGormEvaluator
	}

	dialect := evaluator.dialect
	if dialect == "" {
		dialect = DialectMySQL
	}

	checkedRoot, err := evaluator.getOrCompileCheckedExpr(filter, fieldMap)
	if err != nil {
		return "", nil, status.Errorf(codes.InvalidArgument, "invalid CEL filter expression %q: %v", filter, err)
	}

	whereClause, args, err := TranslateExprWithDialect(checkedRoot, fieldMap, dialect)
	if err != nil {
		return "", nil, status.Errorf(codes.InvalidArgument, "unsupported CEL filter syntax %q: %v", filter, err)
	}
	return whereClause, args, nil
}

func (e *GormEvaluator) getOrCompileCheckedExpr(filter string, fieldMap map[string]string) (*exprpb.Expr, error) {
	cacheKey := buildAstCacheKey(filter, fieldMap)
	if e.astCache != nil {
		if cached, ok := e.astCache.Get(cacheKey); ok && cached != nil {
			return cached, nil
		}
	}

	ast, err := e.compileWithDynamicIdentifiers(e.env, filter, fieldMap)
	if err != nil {
		return nil, err
	}

	checkedExpr, err := cel.AstToCheckedExpr(ast)
	if err != nil {
		return nil, fmt.Errorf("failed to convert CEL AST: %w", err)
	}
	root := checkedExpr.GetExpr()
	if e.astCache != nil && root != nil {
		e.astCache.Put(cacheKey, root)
	}
	return root, nil
}

func buildAstCacheKey(filter string, fieldMap map[string]string) string {
	if len(fieldMap) == 0 {
		return filter
	}
	roots := make([]string, 0, len(fieldMap))
	seen := make(map[string]struct{}, len(fieldMap))
	for k := range fieldMap {
		r := k
		if dot := strings.IndexByte(r, '.'); dot > 0 {
			r = r[:dot]
		}
		if r != "" {
			if _, ok := seen[r]; !ok {
				seen[r] = struct{}{}
				roots = append(roots, r)
			}
		}
	}
	sort.Strings(roots)
	return filter + "||" + strings.Join(roots, ",")
}

func (e *GormEvaluator) compileWithDynamicIdentifiers(baseEnv *cel.Env, filter string, fieldMap map[string]string) (*cel.Ast, error) {
	parsedAst, issues := baseEnv.Parse(filter)
	if issues != nil && issues.Err() != nil {
		return nil, issues.Err()
	}

	checkedAst, checkIssues := baseEnv.Check(parsedAst)
	if checkIssues == nil || checkIssues.Err() == nil {
		return checkedAst, nil
	}

	identSet := make(map[string]struct{})
	for k := range fieldMap {
		root := k
		if dot := strings.IndexByte(root, '.'); dot > 0 {
			root = root[:dot]
		}
		if root != "" {
			identSet[root] = struct{}{}
		}
	}
	parsedExpr, err := cel.AstToParsedExpr(parsedAst)
	if err == nil && parsedExpr.GetExpr() != nil {
		collectAstRootIdentifiers(parsedExpr.GetExpr(), identSet)
	}

	if len(identSet) == 0 {
		return nil, checkIssues.Err()
	}

	dynOpts := make([]cel.EnvOption, 0, len(identSet))
	for name := range identSet {
		dynOpts = append(dynOpts, cel.Variable(name, cel.DynType))
	}
	extEnv, extErr := baseEnv.Extend(dynOpts...)
	if extErr != nil {
		return nil, checkIssues.Err()
	}

	checkedAst2, checkIssues2 := extEnv.Check(parsedAst)
	if checkIssues2 != nil && checkIssues2.Err() != nil {
		return nil, checkIssues2.Err()
	}
	return checkedAst2, nil
}

func collectAstRootIdentifiers(expr *exprpb.Expr, out map[string]struct{}) {
	if expr == nil {
		return
	}
	switch k := expr.GetExprKind().(type) {
	case *exprpb.Expr_IdentExpr:
		name := k.IdentExpr.GetName()
		if name != "" && name != "true" && name != "false" && name != "null" {
			out[name] = struct{}{}
		}
	case *exprpb.Expr_SelectExpr:
		collectAstRootIdentifiers(k.SelectExpr.GetOperand(), out)
	case *exprpb.Expr_CallExpr:
		if k.CallExpr.GetTarget() != nil {
			collectAstRootIdentifiers(k.CallExpr.GetTarget(), out)
		}
		for _, arg := range k.CallExpr.GetArgs() {
			collectAstRootIdentifiers(arg, out)
		}
	case *exprpb.Expr_ListExpr:
		for _, el := range k.ListExpr.GetElements() {
			collectAstRootIdentifiers(el, out)
		}
	case *exprpb.Expr_ComprehensionExpr:
		collectAstRootIdentifiers(k.ComprehensionExpr.GetIterRange(), out)
	}
}

// ApplyFilter parses a Google CEL filter expression using the DefaultGormEvaluator and applies it to a GORM query.
func ApplyFilter(db *gorm.DB, filter string, fieldMap map[string]string) (*gorm.DB, error) {
	return DefaultGormEvaluator.ApplyFilter(db, filter, fieldMap)
}

// CompileAndTranslate parses a CEL filter expression using the DefaultGormEvaluator and returns SQL WHERE clause and args.
func CompileAndTranslate(filter string, fieldMap map[string]string) (string, []any, error) {
	return DefaultGormEvaluator.CompileAndTranslate(filter, fieldMap)
}

// TranslateExpr recursively walks the CEL expression AST and translates it into MySQL-quoted SQL expressions and argument bindings.
func TranslateExpr(expr *exprpb.Expr, fieldMap map[string]string) (string, []any, error) {
	return TranslateExprWithDialect(expr, fieldMap, DialectMySQL)
}

// TranslateExprWithDialect walks the CEL expression AST and translates it into parameterized SQL for the specified SQLDialect.
func TranslateExprWithDialect(expr *exprpb.Expr, fieldMap map[string]string, dialect SQLDialect) (string, []any, error) {
	if expr == nil {
		return "", nil, nil
	}

	switch expr.GetExprKind().(type) {
	case *exprpb.Expr_CallExpr:
		call := expr.GetCallExpr()
		function := call.GetFunction()
		args := call.GetArgs()

		switch function {
		case "_&&_":
			leftSQL, leftArgs, err := TranslateExprWithDialect(args[0], fieldMap, dialect)
			if err != nil {
				return "", nil, err
			}
			rightSQL, rightArgs, err := TranslateExprWithDialect(args[1], fieldMap, dialect)
			if err != nil {
				return "", nil, err
			}
			if leftSQL == "" {
				return rightSQL, rightArgs, nil
			}
			if rightSQL == "" {
				return leftSQL, leftArgs, nil
			}
			return fmt.Sprintf("(%s AND %s)", leftSQL, rightSQL), append(leftArgs, rightArgs...), nil

		case "_||_":
			leftSQL, leftArgs, err := TranslateExprWithDialect(args[0], fieldMap, dialect)
			if err != nil {
				return "", nil, err
			}
			rightSQL, rightArgs, err := TranslateExprWithDialect(args[1], fieldMap, dialect)
			if err != nil {
				return "", nil, err
			}
			if leftSQL == "" {
				return rightSQL, rightArgs, nil
			}
			if rightSQL == "" {
				return leftSQL, leftArgs, nil
			}
			return fmt.Sprintf("(%s OR %s)", leftSQL, rightSQL), append(leftArgs, rightArgs...), nil

		case "_==_", "_!=_", "_<_", "_<=_", "_>_", "_>=_":
			if len(args) != 2 {
				return "", nil, fmt.Errorf("comparison operator %s requires 2 operands", function)
			}
			effectiveFn := function
			colExpr, litExpr := args[0], args[1]
			// Support reversed literal-on-left comparisons (e.g. `"PAID" == status`, `100 < amount`)
			if args[0].GetConstExpr() != nil && args[1].GetConstExpr() == nil {
				colExpr, litExpr = args[1], args[0]
				effectiveFn = flipComparisonOperator(function)
			}

			colName, err := ExtractColumnName(colExpr, fieldMap)
			if err != nil {
				return "", nil, err
			}
			quotedCol, err := FormatSQLColumnChecked(colName, dialect)
			if err != nil {
				return "", nil, err
			}
			val, err := ExtractLiteralValue(litExpr)
			if err != nil {
				return "", nil, err
			}

			op := "="
			switch effectiveFn {
			case "_==_":
				if val == nil {
					return fmt.Sprintf("%s IS NULL", quotedCol), nil, nil
				}
				op = "="
			case "_!=_":
				if val == nil {
					return fmt.Sprintf("%s IS NOT NULL", quotedCol), nil, nil
				}
				op = "!="
			case "_<_":
				op = "<"
			case "_<=_":
				op = "<="
			case "_>_":
				op = ">"
			case "_>=_":
				op = ">="
			}

			return fmt.Sprintf("%s %s ?", quotedCol, op), []any{val}, nil

		case "@in":
			if len(args) != 2 {
				return "", nil, fmt.Errorf("@in operator requires 2 operands")
			}
			colName, err := ExtractColumnName(args[0], fieldMap)
			if err != nil {
				return "", nil, err
			}
			quotedCol, err := FormatSQLColumnChecked(colName, dialect)
			if err != nil {
				return "", nil, err
			}
			vals, err := ExtractListValues(args[1])
			if err != nil {
				return "", nil, err
			}
			if len(vals) == 0 {
				return "1 = 0", nil, nil
			}
			return fmt.Sprintf("%s IN (?)", quotedCol), []any{vals}, nil

		case "!_":
			if len(args) != 1 {
				return "", nil, fmt.Errorf("logical NOT requires 1 operand")
			}
			innerSQL, innerArgs, err := TranslateExprWithDialect(args[0], fieldMap, dialect)
			if err != nil {
				return "", nil, err
			}
			return fmt.Sprintf("NOT (%s)", innerSQL), innerArgs, nil

		case "contains", "startsWith", "endsWith":
			target := call.GetTarget()
			var argExpr *exprpb.Expr
			if target != nil && len(args) == 1 {
				argExpr = args[0]
			} else if target == nil && len(args) == 2 {
				target = args[0]
				argExpr = args[1]
			} else {
				return "", nil, fmt.Errorf("%s requires target column and string literal", function)
			}
			colName, err := ExtractColumnName(target, fieldMap)
			if err != nil {
				return "", nil, err
			}
			quotedCol, err := FormatSQLColumnChecked(colName, dialect)
			if err != nil {
				return "", nil, err
			}
			val, err := ExtractLiteralValue(argExpr)
			if err != nil {
				return "", nil, err
			}
			strVal := fmt.Sprintf("%v", val)
			escaped, hadMeta := escapeLikeLiteral(strVal)
			pattern := "%" + escaped + "%"
			if function == "startsWith" {
				pattern = escaped + "%"
			} else if function == "endsWith" {
				pattern = "%" + escaped
			}
			if hadMeta {
				if dialect == "" || dialect == DialectMySQL {
					return fmt.Sprintf("%s LIKE ? ESCAPE '\\\\'", quotedCol), []any{pattern}, nil
				}
				return fmt.Sprintf(`%s LIKE ? ESCAPE '\'`, quotedCol), []any{pattern}, nil
			}
			return fmt.Sprintf("%s LIKE ?", quotedCol), []any{pattern}, nil

		default:
			return "", nil, fmt.Errorf("unsupported CEL function/operator: %s", function)
		}

	case *exprpb.Expr_IdentExpr:
		colName := MapIdentifier(expr.GetIdentExpr().GetName(), fieldMap)
		quotedCol, err := FormatSQLColumnChecked(colName, dialect)
		if err != nil {
			return "", nil, err
		}
		if dialect == DialectPostgres {
			return fmt.Sprintf("%s = TRUE", quotedCol), nil, nil
		}
		return fmt.Sprintf("%s = 1", quotedCol), nil, nil

	case *exprpb.Expr_SelectExpr:
		sel := expr.GetSelectExpr()
		colName, err := ExtractColumnName(expr, fieldMap)
		if err != nil {
			return "", nil, err
		}
		quotedCol, err := FormatSQLColumnChecked(colName, dialect)
		if err != nil {
			return "", nil, err
		}
		if sel.GetTestOnly() {
			return fmt.Sprintf("%s IS NOT NULL", quotedCol), nil, nil
		}
		if dialect == DialectPostgres {
			return fmt.Sprintf("%s = TRUE", quotedCol), nil, nil
		}
		return fmt.Sprintf("%s = 1", quotedCol), nil, nil

	default:
		return "", nil, fmt.Errorf("unsupported CEL expression kind: %T", expr.GetExprKind())
	}
}

func flipComparisonOperator(fn string) string {
	switch fn {
	case "_<_":
		return "_>_"
	case "_<=_":
		return "_>=_"
	case "_>_":
		return "_<_"
	case "_>=_":
		return "_<=_"
	default:
		return fn
	}
}

func escapeLikeLiteral(s string) (string, bool) {
	if !strings.ContainsAny(s, `%_\`) {
		return s, false
	}
	var b strings.Builder
	b.Grow(len(s) + 4)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '%' || c == '_' || c == '\\' {
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	return b.String(), true
}

// FormatSQLColumnChecked validates colName against SQL injection and quotes it for the target SQLDialect.
func FormatSQLColumnChecked(colName string, dialect SQLDialect) (string, error) {
	clean, ok := SanitizeSQLIdentifier(colName)
	if !ok {
		return "", fmt.Errorf("invalid or unsafe SQL column identifier %q", colName)
	}
	return quoteCleanIdentifier(clean, dialect), nil
}

// FormatSQLColumn backtick-quotes an identifier or table-qualified identifier (e.g. "s.status" -> "`s`.`status`").
func FormatSQLColumn(colName string) string {
	clean, ok := SanitizeSQLIdentifier(colName)
	if !ok {
		return ""
	}
	return quoteCleanIdentifier(clean, DialectMySQL)
}

func quoteCleanIdentifier(clean string, dialect SQLDialect) string {
	quoteSeg := func(seg string) string {
		switch dialect {
		case DialectPostgres, DialectSQLite, DialectOracle:
			return `"` + seg + `"`
		case DialectSQLServer:
			return `[` + seg + `]`
		default:
			return "`" + seg + "`"
		}
	}
	if dot := strings.IndexByte(clean, '.'); dot >= 0 {
		return quoteSeg(clean[:dot]) + "." + quoteSeg(clean[dot+1:])
	}
	return quoteSeg(clean)
}

// ExtractColumnName extracts the target column name from identifier or select expression, mapping aliases if defined.
func ExtractColumnName(expr *exprpb.Expr, fieldMap map[string]string) (string, error) {
	switch k := expr.GetExprKind().(type) {
	case *exprpb.Expr_IdentExpr:
		return MapIdentifier(k.IdentExpr.GetName(), fieldMap), nil
	case *exprpb.Expr_SelectExpr:
		field := k.SelectExpr.GetField()
		if op := k.SelectExpr.GetOperand(); op != nil && op.GetIdentExpr() != nil && fieldMap != nil {
			opName := op.GetIdentExpr().GetName()
			snakeField := ToSnakeCase(field)
			snakeOp := ToSnakeCase(opName)
			candidates := [4]string{
				opName + "." + field,
				opName + "." + snakeField,
				snakeOp + "." + field,
				snakeOp + "." + snakeField,
			}
			for _, cand := range candidates {
				if mapped, ok := fieldMap[cand]; ok {
					return mapped, nil
				}
			}
		}
		return MapIdentifier(field, fieldMap), nil
	default:
		return "", fmt.Errorf("expected identifier or property select, got %T", expr.GetExprKind())
	}
}

// MapIdentifier maps an identifier or camelCase alias to its physical database column.
func MapIdentifier(ident string, fieldMap map[string]string) string {
	if fieldMap != nil {
		if mapped, ok := fieldMap[ident]; ok {
			return mapped
		}
		if mapped, ok := fieldMap[ToSnakeCase(ident)]; ok {
			return mapped
		}
	}
	return ident
}

// ExtractLiteralValue extracts primitive constant values from a CEL expression node.
func ExtractLiteralValue(expr *exprpb.Expr) (any, error) {
	constExpr := expr.GetConstExpr()
	if constExpr == nil {
		return nil, fmt.Errorf("expected constant literal, got %T", expr.GetExprKind())
	}

	switch c := constExpr.GetConstantKind().(type) {
	case *exprpb.Constant_StringValue:
		return c.StringValue, nil
	case *exprpb.Constant_Int64Value:
		return c.Int64Value, nil
	case *exprpb.Constant_Uint64Value:
		return c.Uint64Value, nil
	case *exprpb.Constant_DoubleValue:
		return c.DoubleValue, nil
	case *exprpb.Constant_BoolValue:
		return c.BoolValue, nil
	case *exprpb.Constant_NullValue:
		return nil, nil
	default:
		return nil, fmt.Errorf("unsupported constant type: %T", constExpr.GetConstantKind())
	}
}

// ExtractListValues extracts a slice of literal values from a CEL list expression.
func ExtractListValues(expr *exprpb.Expr) ([]any, error) {
	listExpr := expr.GetListExpr()
	if listExpr == nil {
		return nil, fmt.Errorf("expected list literal for IN clause, got %T", expr.GetExprKind())
	}

	elems := listExpr.GetElements()
	values := make([]any, 0, len(elems))
	for _, elem := range elems {
		val, err := ExtractLiteralValue(elem)
		if err != nil {
			return nil, err
		}
		values = append(values, val)
	}
	return values, nil
}
