package celqueryengine

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"gorm.io/gen/field"
	"gorm.io/gorm"
)

// Numeric constrains Go integer and floating-point scalar types supported by NumberField[T, N].
type Numeric interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 |
		~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 |
		~float32 | ~float64
}

// Expr represents a strongly-typed, composable Google CEL (AIP-160) boolean or value expression.
type Expr interface {
	// ToCel renders the canonical Google CEL (AIP-160) expression string.
	ToCel() string
	// String implements fmt.Stringer and returns ToCel().
	String() string
	// And combines this expression with one or more expressions using logical AND (`&&`).
	And(others ...Expr) Expr
	// Or combines this expression with one or more expressions using logical OR (`||`).
	Or(others ...Expr) Expr
	// Not negates this expression (`!(...)`).
	Not() Expr
}

// Field represents a strongly-typed model/DTO property descriptor usable in both
// CEL filter expressions (AIP-160) and FieldMask projections (AIP-157).
type Field interface {
	// FieldPath returns the canonical dot-separated CEL / JSON path (e.g., "customer.tier" or "currentStatus").
	FieldPath() string
	// ProtoFieldName returns the snake_case Protobuf wire path (e.g., "customer.tier" or "current_status").
	ProtoFieldName() string
	// ColumnName returns the mapped physical database column name (e.g., "CurrentStatus").
	ColumnName() string
}

type rawCelExpr struct {
	cel      string
	compound bool
}

func newExpr(cel string, compound bool) Expr {
	return rawCelExpr{cel: cel, compound: compound}
}

// Raw wraps an arbitrary Google CEL snippet into a composable Expr node.
func Raw(celSnippet string) Expr {
	trimmed := strings.TrimSpace(celSnippet)
	compound := strings.Contains(trimmed, " && ") || strings.Contains(trimmed, " || ")
	return newExpr(trimmed, compound)
}

func (e rawCelExpr) ToCel() string  { return e.cel }
func (e rawCelExpr) String() string { return e.cel }

func (e rawCelExpr) And(others ...Expr) Expr {
	all := make([]Expr, 0, 1+len(others))
	all = append(all, e)
	all = append(all, others...)
	return And(all...)
}

func (e rawCelExpr) Or(others ...Expr) Expr {
	all := make([]Expr, 0, 1+len(others))
	all = append(all, e)
	all = append(all, others...)
	return Or(all...)
}

func (e rawCelExpr) Not() Expr {
	return Not(e)
}

// And combines multiple typed CEL expressions with logical `&&`.
func And(exprs ...Expr) Expr {
	parts := make([]string, 0, len(exprs))
	for _, ex := range exprs {
		if ex == nil {
			continue
		}
		s := strings.TrimSpace(ex.ToCel())
		if s == "" {
			continue
		}
		if raw, ok := ex.(rawCelExpr); ok && raw.compound && strings.Contains(s, " || ") {
			parts = append(parts, "("+s+")")
		} else {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		return newExpr("", false)
	}
	if len(parts) == 1 {
		return newExpr(parts[0], false)
	}
	return newExpr(strings.Join(parts, " && "), true)
}

// All is an alias for And(...).
func All(exprs ...Expr) Expr {
	return And(exprs...)
}

// Or combines multiple typed CEL expressions with logical `||`.
func Or(exprs ...Expr) Expr {
	parts := make([]string, 0, len(exprs))
	for _, ex := range exprs {
		if ex == nil {
			continue
		}
		s := strings.TrimSpace(ex.ToCel())
		if s == "" {
			continue
		}
		if raw, ok := ex.(rawCelExpr); ok && raw.compound {
			parts = append(parts, "("+s+")")
		} else {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		return newExpr("", false)
	}
	if len(parts) == 1 {
		return newExpr(parts[0], false)
	}
	return newExpr(strings.Join(parts, " || "), true)
}

// Any is an alias for Or(...).
func Any(exprs ...Expr) Expr {
	return Or(exprs...)
}

// Not negates a typed CEL expression (`!(...)`).
func Not(expr Expr) Expr {
	if expr == nil {
		return newExpr("", false)
	}
	s := strings.TrimSpace(expr.ToCel())
	if s == "" {
		return newExpr("", false)
	}
	if raw, ok := expr.(rawCelExpr); ok && raw.compound {
		return newExpr("!("+s+")", false)
	}
	return newExpr("!"+s, false)
}

// Cond builds a CEL ternary conditional expression (`condition ? trueExpr : falseExpr`).
func Cond(condition Expr, trueExpr Expr, falseExpr Expr) Expr {
	return newExpr(fmt.Sprintf("(%s ? %s : %s)", condition.ToCel(), trueExpr.ToCel(), falseExpr.ToCel()), true)
}

// FormatCelLiteral formats any Go scalar value into its canonical Google CEL literal representation.
func FormatCelLiteral(v any) string {
	switch val := v.(type) {
	case nil:
		return "null"
	case string:
		return strconv.Quote(val)
	case bool:
		if val {
			return "true"
		}
		return "false"
	case time.Time:
		return strconv.Quote(val.UTC().Format(time.RFC3339Nano))
	case int:
		return strconv.Itoa(val)
	case int8:
		return strconv.FormatInt(int64(val), 10)
	case int16:
		return strconv.FormatInt(int64(val), 10)
	case int32:
		return strconv.FormatInt(int64(val), 10)
	case int64:
		return strconv.FormatInt(val, 10)
	case uint:
		return strconv.FormatUint(uint64(val), 10)
	case uint8:
		return strconv.FormatUint(uint64(val), 10)
	case uint16:
		return strconv.FormatUint(uint64(val), 10)
	case uint32:
		return strconv.FormatUint(uint64(val), 10)
	case uint64:
		return strconv.FormatUint(val, 10)
	case float32:
		return strconv.FormatFloat(float64(val), 'f', -1, 32)
	case float64:
		return strconv.FormatFloat(val, 'f', -1, 64)
	case fmt.Stringer:
		return strconv.Quote(val.String())
	default:
		return strconv.Quote(fmt.Sprintf("%v", val))
	}
}

type baseField struct {
	path      string
	protoName string
	column    string
}

// JoinFieldPrefix joins an optional dot-separated prefix with a field name (e.g., "customer" + "tier" -> "customer.tier").
func JoinFieldPrefix(prefix string, name string) string {
	if prefix == "" {
		return name
	}
	if name == "" {
		return prefix
	}
	return prefix + "." + name
}

func newBaseField(prefix string, path string, protoName string, column string) baseField {
	fullPath := path
	fullProto := protoName
	if fullProto == "" {
		fullProto = ToSnakeCase(path)
	}
	if prefix != "" {
		fullPath = prefix + "." + path
		fullProto = prefix + "." + fullProto
	}
	if column == "" {
		column = path
	}
	return baseField{
		path:      fullPath,
		protoName: fullProto,
		column:    column,
	}
}

func (b baseField) FieldPath() string      { return b.path }
func (b baseField) ProtoFieldName() string { return b.protoName }
func (b baseField) ColumnName() string     { return b.column }

// =============================================================================
// 1. StringField[T] — Strongly-Typed String Property Descriptor
// =============================================================================

type StringField[T any] struct {
	baseField
}

func NewStringField[T any](path string, protoName string, column string) StringField[T] {
	return StringField[T]{baseField: newBaseField("", path, protoName, column)}
}

func NewPrefixedStringField[T any](prefix string, path string, protoName string, column string) StringField[T] {
	return StringField[T]{baseField: newBaseField(prefix, path, protoName, column)}
}

func (f StringField[T]) Eq(val string) Expr {
	return newExpr(fmt.Sprintf("%s == %s", f.path, FormatCelLiteral(val)), false)
}

func (f StringField[T]) Neq(val string) Expr {
	return newExpr(fmt.Sprintf("%s != %s", f.path, FormatCelLiteral(val)), false)
}

func (f StringField[T]) Lt(val string) Expr {
	return newExpr(fmt.Sprintf("%s < %s", f.path, FormatCelLiteral(val)), false)
}

func (f StringField[T]) Lte(val string) Expr {
	return newExpr(fmt.Sprintf("%s <= %s", f.path, FormatCelLiteral(val)), false)
}

func (f StringField[T]) Gt(val string) Expr {
	return newExpr(fmt.Sprintf("%s > %s", f.path, FormatCelLiteral(val)), false)
}

func (f StringField[T]) Gte(val string) Expr {
	return newExpr(fmt.Sprintf("%s >= %s", f.path, FormatCelLiteral(val)), false)
}

func (f StringField[T]) In(values ...string) Expr {
	quoted := make([]string, len(values))
	for i, v := range values {
		quoted[i] = FormatCelLiteral(v)
	}
	return newExpr(fmt.Sprintf("%s in [%s]", f.path, strings.Join(quoted, ", ")), false)
}

func (f StringField[T]) NotIn(values ...string) Expr {
	return Not(f.In(values...))
}

func (f StringField[T]) Contains(substr string) Expr {
	return newExpr(fmt.Sprintf("%s.contains(%s)", f.path, FormatCelLiteral(substr)), false)
}

func (f StringField[T]) StartsWith(prefix string) Expr {
	return newExpr(fmt.Sprintf("%s.startsWith(%s)", f.path, FormatCelLiteral(prefix)), false)
}

func (f StringField[T]) EndsWith(suffix string) Expr {
	return newExpr(fmt.Sprintf("%s.endsWith(%s)", f.path, FormatCelLiteral(suffix)), false)
}

func (f StringField[T]) Matches(regexPattern string) Expr {
	return newExpr(fmt.Sprintf("%s.matches(%s)", f.path, FormatCelLiteral(regexPattern)), false)
}

func (f StringField[T]) IsEmpty() Expr {
	return newExpr(fmt.Sprintf(`%s == ""`, f.path), false)
}

func (f StringField[T]) IsNotEmpty() Expr {
	return newExpr(fmt.Sprintf(`%s != ""`, f.path), false)
}

func (f StringField[T]) Has() Expr {
	return newExpr(fmt.Sprintf("has(%s)", f.path), false)
}

// =============================================================================
// 2. NumberField[T, N] — Strongly-Typed Numeric Property Descriptor
// =============================================================================

type NumberField[T any, N Numeric] struct {
	baseField
}

func NewNumberField[T any, N Numeric](path string, protoName string, column string) NumberField[T, N] {
	return NumberField[T, N]{baseField: newBaseField("", path, protoName, column)}
}

func NewPrefixedNumberField[T any, N Numeric](prefix string, path string, protoName string, column string) NumberField[T, N] {
	return NumberField[T, N]{baseField: newBaseField(prefix, path, protoName, column)}
}

func (f NumberField[T, N]) Eq(val N) Expr {
	return newExpr(fmt.Sprintf("%s == %s", f.path, FormatCelLiteral(val)), false)
}

func (f NumberField[T, N]) Neq(val N) Expr {
	return newExpr(fmt.Sprintf("%s != %s", f.path, FormatCelLiteral(val)), false)
}

func (f NumberField[T, N]) Lt(val N) Expr {
	return newExpr(fmt.Sprintf("%s < %s", f.path, FormatCelLiteral(val)), false)
}

func (f NumberField[T, N]) Lte(val N) Expr {
	return newExpr(fmt.Sprintf("%s <= %s", f.path, FormatCelLiteral(val)), false)
}

func (f NumberField[T, N]) Gt(val N) Expr {
	return newExpr(fmt.Sprintf("%s > %s", f.path, FormatCelLiteral(val)), false)
}

func (f NumberField[T, N]) Gte(val N) Expr {
	return newExpr(fmt.Sprintf("%s >= %s", f.path, FormatCelLiteral(val)), false)
}

func (f NumberField[T, N]) Between(minVal N, maxVal N) Expr {
	return And(f.Gte(minVal), f.Lte(maxVal))
}

func (f NumberField[T, N]) In(values ...N) Expr {
	formatted := make([]string, len(values))
	for i, v := range values {
		formatted[i] = FormatCelLiteral(v)
	}
	return newExpr(fmt.Sprintf("%s in [%s]", f.path, strings.Join(formatted, ", ")), false)
}

func (f NumberField[T, N]) NotIn(values ...N) Expr {
	return Not(f.In(values...))
}

func (f NumberField[T, N]) Has() Expr {
	return newExpr(fmt.Sprintf("has(%s)", f.path), false)
}

// =============================================================================
// 3. BoolField[T] — Strongly-Typed Boolean Property Descriptor
// =============================================================================

type BoolField[T any] struct {
	baseField
}

func NewBoolField[T any](path string, protoName string, column string) BoolField[T] {
	return BoolField[T]{baseField: newBaseField("", path, protoName, column)}
}

func NewPrefixedBoolField[T any](prefix string, path string, protoName string, column string) BoolField[T] {
	return BoolField[T]{baseField: newBaseField(prefix, path, protoName, column)}
}

func (f BoolField[T]) Eq(val bool) Expr {
	return newExpr(fmt.Sprintf("%s == %s", f.path, FormatCelLiteral(val)), false)
}

func (f BoolField[T]) Neq(val bool) Expr {
	return newExpr(fmt.Sprintf("%s != %s", f.path, FormatCelLiteral(val)), false)
}

func (f BoolField[T]) IsTrue() Expr {
	return newExpr(fmt.Sprintf("%s == true", f.path), false)
}

func (f BoolField[T]) IsFalse() Expr {
	return newExpr(fmt.Sprintf("%s == false", f.path), false)
}

func (f BoolField[T]) Has() Expr {
	return newExpr(fmt.Sprintf("has(%s)", f.path), false)
}

// =============================================================================
// 4. TimeField[T] — Strongly-Typed Timestamp Property Descriptor
// =============================================================================

type TimeField[T any] struct {
	baseField
}

func NewTimeField[T any](path string, protoName string, column string) TimeField[T] {
	return TimeField[T]{baseField: newBaseField("", path, protoName, column)}
}

func NewPrefixedTimeField[T any](prefix string, path string, protoName string, column string) TimeField[T] {
	return TimeField[T]{baseField: newBaseField(prefix, path, protoName, column)}
}

func (f TimeField[T]) Eq(t time.Time) Expr {
	return newExpr(fmt.Sprintf("%s == %s", f.path, FormatCelLiteral(t)), false)
}

func (f TimeField[T]) Neq(t time.Time) Expr {
	return newExpr(fmt.Sprintf("%s != %s", f.path, FormatCelLiteral(t)), false)
}

func (f TimeField[T]) Before(t time.Time) Expr {
	return newExpr(fmt.Sprintf("%s < %s", f.path, FormatCelLiteral(t)), false)
}

func (f TimeField[T]) BeforeOrEqual(t time.Time) Expr {
	return newExpr(fmt.Sprintf("%s <= %s", f.path, FormatCelLiteral(t)), false)
}

func (f TimeField[T]) After(t time.Time) Expr {
	return newExpr(fmt.Sprintf("%s > %s", f.path, FormatCelLiteral(t)), false)
}

func (f TimeField[T]) AfterOrEqual(t time.Time) Expr {
	return newExpr(fmt.Sprintf("%s >= %s", f.path, FormatCelLiteral(t)), false)
}

func (f TimeField[T]) Between(start time.Time, end time.Time) Expr {
	return And(f.AfterOrEqual(start), f.BeforeOrEqual(end))
}

func (f TimeField[T]) Has() Expr {
	return newExpr(fmt.Sprintf("has(%s)", f.path), false)
}

// =============================================================================
// 5. EnumField[T, E] — Strongly-Typed Protobuf / Domain Enum Descriptor
// =============================================================================

type EnumField[T any, E comparable] struct {
	baseField
}

func NewEnumField[T any, E comparable](path string, protoName string, column string) EnumField[T, E] {
	return EnumField[T, E]{baseField: newBaseField("", path, protoName, column)}
}

func NewPrefixedEnumField[T any, E comparable](prefix string, path string, protoName string, column string) EnumField[T, E] {
	return EnumField[T, E]{baseField: newBaseField(prefix, path, protoName, column)}
}

func formatEnumValue[E comparable](val E) string {
	if s, ok := any(val).(fmt.Stringer); ok {
		return strconv.Quote(s.String())
	}
	return FormatCelLiteral(val)
}

func (f EnumField[T, E]) Eq(val E) Expr {
	return newExpr(fmt.Sprintf("%s == %s", f.path, formatEnumValue(val)), false)
}

func (f EnumField[T, E]) Neq(val E) Expr {
	return newExpr(fmt.Sprintf("%s != %s", f.path, formatEnumValue(val)), false)
}

func (f EnumField[T, E]) In(values ...E) Expr {
	formatted := make([]string, len(values))
	for i, v := range values {
		formatted[i] = formatEnumValue(v)
	}
	return newExpr(fmt.Sprintf("%s in [%s]", f.path, strings.Join(formatted, ", ")), false)
}

func (f EnumField[T, E]) NotIn(values ...E) Expr {
	return Not(f.In(values...))
}

// =============================================================================
// 6. SliceField[T, E] & MapField[T, K, V] — Repeated & Map Descriptors
// =============================================================================

type SliceField[T any, E any] struct {
	baseField
}

func NewSliceField[T any, E any](path string, protoName string, column string) SliceField[T, E] {
	return SliceField[T, E]{baseField: newBaseField("", path, protoName, column)}
}

func NewPrefixedSliceField[T any, E any](prefix string, path string, protoName string, column string) SliceField[T, E] {
	return SliceField[T, E]{baseField: newBaseField(prefix, path, protoName, column)}
}

func (f SliceField[T, E]) Contains(elem E) Expr {
	return newExpr(fmt.Sprintf("%s in %s", FormatCelLiteral(elem), f.path), false)
}

func (f SliceField[T, E]) SizeEq(n int) Expr {
	return newExpr(fmt.Sprintf("size(%s) == %d", f.path, n), false)
}

func (f SliceField[T, E]) SizeGt(n int) Expr {
	return newExpr(fmt.Sprintf("size(%s) > %d", f.path, n), false)
}

func (f SliceField[T, E]) SizeGte(n int) Expr {
	return newExpr(fmt.Sprintf("size(%s) >= %d", f.path, n), false)
}

func (f SliceField[T, E]) IsEmpty() Expr {
	return f.SizeEq(0)
}

func (f SliceField[T, E]) IsNotEmpty() Expr {
	return f.SizeGt(0)
}

// Exists builds a CEL `collection.exists(itemVar, predicate)` comprehension macro.
func (f SliceField[T, E]) Exists(itemVar string, buildPredicate func(itemVar string) Expr) Expr {
	if itemVar == "" {
		itemVar = "item"
	}
	pred := buildPredicate(itemVar)
	return newExpr(fmt.Sprintf("%s.exists(%s, %s)", f.path, itemVar, pred.ToCel()), false)
}

// All builds a CEL `collection.all(itemVar, predicate)` comprehension macro.
func (f SliceField[T, E]) All(itemVar string, buildPredicate func(itemVar string) Expr) Expr {
	if itemVar == "" {
		itemVar = "item"
	}
	pred := buildPredicate(itemVar)
	return newExpr(fmt.Sprintf("%s.all(%s, %s)", f.path, itemVar, pred.ToCel()), false)
}

// ExistsWith builds a CEL `collection.exists(itemVar, ...)` macro using a typed sub-message descriptor factory.
func ExistsWith[T any, E any, D any](
	slice SliceField[T, E],
	itemVar string,
	factory func(prefix string) D,
	buildPredicate func(item D) Expr,
) Expr {
	if itemVar == "" {
		itemVar = "item"
	}
	descriptor := factory(itemVar)
	pred := buildPredicate(descriptor)
	return newExpr(fmt.Sprintf("%s.exists(%s, %s)", slice.FieldPath(), itemVar, pred.ToCel()), false)
}

// AllWith builds a CEL `collection.all(itemVar, ...)` macro using a typed sub-message descriptor factory.
func AllWith[T any, E any, D any](
	slice SliceField[T, E],
	itemVar string,
	factory func(prefix string) D,
	buildPredicate func(item D) Expr,
) Expr {
	if itemVar == "" {
		itemVar = "item"
	}
	descriptor := factory(itemVar)
	pred := buildPredicate(descriptor)
	return newExpr(fmt.Sprintf("%s.all(%s, %s)", slice.FieldPath(), itemVar, pred.ToCel()), false)
}

type MapField[T any, K comparable, V any] struct {
	baseField
}

func NewMapField[T any, K comparable, V any](path string, protoName string, column string) MapField[T, K, V] {
	return MapField[T, K, V]{baseField: newBaseField("", path, protoName, column)}
}

func NewPrefixedMapField[T any, K comparable, V any](prefix string, path string, protoName string, column string) MapField[T, K, V] {
	return MapField[T, K, V]{baseField: newBaseField(prefix, path, protoName, column)}
}

func (f MapField[T, K, V]) HasKey(key K) Expr {
	return newExpr(fmt.Sprintf("%s in %s", FormatCelLiteral(key), f.path), false)
}

func (f MapField[T, K, V]) KeyEq(key K, val V) Expr {
	return newExpr(fmt.Sprintf("%s[%s] == %s", f.path, FormatCelLiteral(key), FormatCelLiteral(val)), false)
}

// =============================================================================
// 7. Bridge for gorm.io/gen Typed Field Descriptors (`DataModel/dao/query`)
// =============================================================================

// FromGormString wraps a `gorm.io/gen/field` descriptor (`query.Entity.FieldName`) as a typed CEL StringField.
func FromGormString[T any](gormField field.Expr) StringField[T] {
	col := string(gormField.ColumnName())
	return NewStringField[T](col, ToSnakeCase(col), col)
}

// FromGormNumber wraps a `gorm.io/gen/field` descriptor (`query.Entity.FieldName`) as a typed CEL NumberField.
func FromGormNumber[T any, N Numeric](gormField field.Expr) NumberField[T, N] {
	col := string(gormField.ColumnName())
	return NewNumberField[T, N](col, ToSnakeCase(col), col)
}

// FromGormBool wraps a `gorm.io/gen/field` descriptor (`query.Entity.FieldName`) as a typed CEL BoolField.
func FromGormBool[T any](gormField field.Expr) BoolField[T] {
	col := string(gormField.ColumnName())
	return NewBoolField[T](col, ToSnakeCase(col), col)
}

// FromGormTime wraps a `gorm.io/gen/field` descriptor (`query.Entity.FieldName`) as a typed CEL TimeField.
func FromGormTime[T any](gormField field.Expr) TimeField[T] {
	col := string(gormField.ColumnName())
	return NewTimeField[T](col, ToSnakeCase(col), col)
}

// =============================================================================
// 8. QueryBuilder[T] — Fluent Typed CEL & FieldMask Builder
// =============================================================================

type QueryBuilder[T any] struct {
	exprs     []Expr
	maskPaths []string
	fieldMap  map[string]string
	compiler  *CelCompiler
}

// NewQuery creates a new strongly-typed fluent CEL & FieldMask query builder for model T.
func NewQuery[T any](fieldMap ...map[string]string) *QueryBuilder[T] {
	fm := make(map[string]string)
	if len(fieldMap) > 0 && fieldMap[0] != nil {
		for k, v := range fieldMap[0] {
			fm[k] = v
		}
	}
	return &QueryBuilder[T]{
		fieldMap: fm,
		compiler: DefaultCompiler,
	}
}

func (q *QueryBuilder[T]) WithCompiler(c *CelCompiler) *QueryBuilder[T] {
	if c != nil {
		q.compiler = c
	}
	return q
}

func (q *QueryBuilder[T]) MapColumn(celField string, dbColumn string) *QueryBuilder[T] {
	q.fieldMap[celField] = dbColumn
	return q
}

func (q *QueryBuilder[T]) Where(exprs ...Expr) *QueryBuilder[T] {
	return q.And(exprs...)
}

func (q *QueryBuilder[T]) And(exprs ...Expr) *QueryBuilder[T] {
	for _, e := range exprs {
		if e != nil && strings.TrimSpace(e.ToCel()) != "" {
			q.exprs = append(q.exprs, e)
		}
	}
	return q
}

func (q *QueryBuilder[T]) AndNot(expr Expr) *QueryBuilder[T] {
	if expr != nil && strings.TrimSpace(expr.ToCel()) != "" {
		q.exprs = append(q.exprs, Not(expr))
	}
	return q
}

func (q *QueryBuilder[T]) Or(exprs ...Expr) *QueryBuilder[T] {
	orExpr := Or(exprs...)
	if strings.TrimSpace(orExpr.ToCel()) == "" {
		return q
	}
	if len(q.exprs) == 0 {
		q.exprs = append(q.exprs, orExpr)
		return q
	}
	combined := Or(And(q.exprs...), orExpr)
	q.exprs = []Expr{combined}
	return q
}

// SelectMask adds strongly-typed Field descriptors to the AIP-157 FieldMask projection list.
func (q *QueryBuilder[T]) SelectMask(fields ...Field) *QueryBuilder[T] {
	for _, f := range fields {
		if f == nil {
			continue
		}
		p := f.FieldPath()
		if p != "" {
			q.maskPaths = append(q.maskPaths, p)
			if f.ColumnName() != "" && q.fieldMap[p] == "" {
				q.fieldMap[p] = f.ColumnName()
			}
		}
	}
	return q
}

// ToCel returns the composed canonical Google CEL (AIP-160) filter string.
func (q *QueryBuilder[T]) ToCel() string {
	return And(q.exprs...).ToCel()
}

// String implements fmt.Stringer and returns ToCel().
func (q *QueryBuilder[T]) String() string {
	return q.ToCel()
}

// FieldMaskPaths returns the selected AIP-157 FieldMask path strings.
func (q *QueryBuilder[T]) FieldMaskPaths() []string {
	out := make([]string, len(q.maskPaths))
	copy(out, q.maskPaths)
	return out
}

// FieldMask returns a `google.golang.org/protobuf/types/known/fieldmaskpb.FieldMask` built from SelectMask(...).
func (q *QueryBuilder[T]) FieldMask() *fieldmaskpb.FieldMask {
	return &fieldmaskpb.FieldMask{Paths: q.FieldMaskPaths()}
}

// CompileSQL compiles the typed CEL query into a parameterized SQL WHERE clause and arguments.
func (q *QueryBuilder[T]) CompileSQL() (string, []any, error) {
	celFilter := q.ToCel()
	if celFilter == "" {
		return "", nil, nil
	}
	return q.compiler.CompileAndTranslate(celFilter, q.fieldMap)
}

// ApplyGorm applies both the compiled CEL WHERE filter and the AIP-157 FieldMask projection to a *gorm.DB session.
func (q *QueryBuilder[T]) ApplyGorm(db *gorm.DB) (*gorm.DB, error) {
	var err error
	celFilter := q.ToCel()
	if celFilter != "" {
		db, err = q.compiler.ApplyFilter(db, celFilter, q.fieldMap)
		if err != nil {
			return nil, err
		}
	}
	if len(q.maskPaths) > 0 {
		db = ApplyFieldMask(db, q.FieldMask(), q.fieldMap)
	}
	return db, nil
}

// =============================================================================
// 9. Package & Compiler Convenience Helpers for Typed Expr & Field Slices
// =============================================================================

// BuildFieldMask constructs a protobuf `*fieldmaskpb.FieldMask` from strongly-typed Field descriptors.
func BuildFieldMask(fields ...Field) *fieldmaskpb.FieldMask {
	return &fieldmaskpb.FieldMask{Paths: BuildFieldMaskPaths(fields...)}
}

// BuildFieldMaskPaths extracts canonical dot-separated FieldMask paths from strongly-typed Field descriptors.
func BuildFieldMaskPaths(fields ...Field) []string {
	paths := make([]string, 0, len(fields))
	for _, f := range fields {
		if f != nil && f.FieldPath() != "" {
			paths = append(paths, f.FieldPath())
		}
	}
	return paths
}

// ApplyTypedFilter applies a strongly-typed CEL Expr to a GORM query.
func (c *CelCompiler) ApplyTypedFilter(db *gorm.DB, expr Expr, fieldMap map[string]string) (*gorm.DB, error) {
	if expr == nil {
		return db, nil
	}
	return c.ApplyFilter(db, expr.ToCel(), fieldMap)
}

// ApplyTypedFilter applies a strongly-typed CEL Expr to a GORM query using DefaultCompiler.
func ApplyTypedFilter(db *gorm.DB, expr Expr, fieldMap map[string]string) (*gorm.DB, error) {
	return DefaultCompiler.ApplyTypedFilter(db, expr, fieldMap)
}

// CompileAndTranslateTyped compiles a strongly-typed CEL Expr into a parameterized SQL WHERE clause.
func (c *CelCompiler) CompileAndTranslateTyped(expr Expr, fieldMap map[string]string) (string, []any, error) {
	if expr == nil {
		return "", nil, nil
	}
	return c.CompileAndTranslate(expr.ToCel(), fieldMap)
}

// CompileAndTranslateTyped compiles a strongly-typed CEL Expr into a parameterized SQL WHERE clause using DefaultCompiler.
func CompileAndTranslateTyped(expr Expr, fieldMap map[string]string) (string, []any, error) {
	return DefaultCompiler.CompileAndTranslateTyped(expr, fieldMap)
}

// ApplyTypedFieldMask projects only the requested strongly-typed Field descriptors in GORM (AIP-157).
func ApplyTypedFieldMask(db *gorm.DB, fieldMap map[string]string, fields ...Field) *gorm.DB {
	if len(fields) == 0 {
		return db
	}
	mergedMap := make(map[string]string)
	for k, v := range fieldMap {
		mergedMap[k] = v
	}
	for _, f := range fields {
		if f != nil && f.ColumnName() != "" && mergedMap[f.FieldPath()] == "" {
			mergedMap[f.FieldPath()] = f.ColumnName()
		}
	}
	return ApplyFieldMask(db, BuildFieldMask(fields...), mergedMap)
}

// EvaluateObjectExpr evaluates a strongly-typed CEL Expr against a native Go struct/pointer graph without JSON serialization.
func EvaluateObjectExpr(expr Expr, rootVarName string, input any) (bool, error) {
	if expr == nil {
		return true, nil
	}
	return EvaluateObject(expr.ToCel(), rootVarName, input)
}

// EvaluateTypedObjectExpr evaluates a strongly-typed CEL Expr against a cold-registered Go struct `T`.
func EvaluateTypedObjectExpr[T any](token GraphTypeToken[T], expr Expr, rootVarName string, input T) (bool, error) {
	if expr == nil {
		return true, nil
	}
	return EvaluateTypedObject(token, expr.ToCel(), rootVarName, input)
}

// FilterSliceExpr filters a strongly-typed Go slice `[]T` using a typed CEL Expr without JSON serialization.
func FilterSliceExpr[T any](items []T, itemVarName string, expr Expr) ([]T, error) {
	if expr == nil {
		return items, nil
	}
	return FilterSlice(items, itemVarName, expr.ToCel())
}

// FilterGraphObjectExpr prunes a nested slice deep inside a native Go struct/pointer graph using a typed SliceField and Expr (Copy-on-Write).
func FilterGraphObjectExpr[T any](root T, collectionField Field, itemVarName string, expr Expr, mode ...QueryMode) (T, error) {
	if expr == nil || collectionField == nil {
		return root, nil
	}
	return FilterGraphObject(root, collectionField.FieldPath(), itemVarName, expr.ToCel(), mode...)
}

// ApplyObjectTypedFieldMask applies strongly-typed Field descriptors as an AIP-157 FieldMask on a native Go struct/pointer graph (Copy-on-Write).
func ApplyObjectTypedFieldMask[T any](source T, fields ...Field) (T, error) {
	return ApplyObjectFieldMask(source, BuildFieldMaskPaths(fields...))
}
