package celext

import (
	crand "crypto/rand"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/operators"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
	"cel.dev/cel-go/ext"
	"cel.dev/cel-go/interpreter"
)

func toLowerCamelCaseKey(s string) string {
	if !strings.Contains(s, "_") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	prevUnderscore := false
	for _, r := range s {
		if r == '_' {
			prevUnderscore = true
			continue
		}
		if prevUnderscore {
			if r >= 'a' && r <= 'z' {
				r -= 'a' - 'A'
			}
			prevUnderscore = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

func toSnakeCaseKey(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 4)
	for i, r := range s {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte('_')
			}
			b.WriteRune(r + ('a' - 'A'))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// DesugarHyphenatedSelectors rewrites XML `@Attribute` selectors (`.@LocationCode`, `/@LocationCode` -> `.LocationCode`)
// and contiguous hyphenated property accesses following a dot (such as `input.Soapui-version` or
// `response.soapui-project.interface` -> `input.Soapui_version`, `response.soapui_project.interface`)
// outside string literals.
func DesugarHyphenatedSelectors(expr string) string {
	res, _, _ := DesugarSelectorsWithFlags(expr)
	return res
}

// DesugarSelectorsWithFlags performs selector desugaring outside string literals and reports
// whether XML `@Attribute` notation (`.@Attr` / `/@Attr`) or hyphenated property selectors (`.foo-bar`) were rewritten.
func DesugarSelectorsWithFlags(expr string) (desugared string, hadAtAttr bool, hadHyphen bool) {
	hasHyphen := strings.Contains(expr, "-")
	hasAt := strings.Contains(expr, "@")
	if !hasHyphen && !hasAt {
		return expr, false, false
	}

	// Pass 1: Desugar `.@Ident` and `/@Ident` outside string literals into `.Ident`
	cur := expr
	if hasAt {
		var sb strings.Builder
		sb.Grow(len(cur))
		var inQuote byte
		n := len(cur)
		for i := 0; i < n; i++ {
			ch := cur[i]
			if inQuote != 0 {
				sb.WriteByte(ch)
				if ch == '\\' && i+1 < n {
					i++
					sb.WriteByte(cur[i])
					continue
				}
				if ch == inQuote {
					inQuote = 0
				}
				continue
			}
			if ch == '"' || ch == '\'' {
				inQuote = ch
				sb.WriteByte(ch)
				continue
			}
			if (ch == '.' || ch == '/') && i+2 < n && cur[i+1] == '@' && isIdentStart(cur[i+2]) {
				sb.WriteByte('.')
				i++ // skip '@'
				hadAtAttr = true
				continue
			}
			if ch == '@' && i == 0 && i+1 < n && isIdentStart(cur[i+1]) {
				hadAtAttr = true
				continue
			}
			sb.WriteByte(ch)
		}
		cur = sb.String()
	}

	if !hasHyphen {
		return cur, hadAtAttr, false
	}

	// Pass 2: Desugar contiguous hyphenated property accesses following a dot (`.a-b` -> `.a_b`)
	n := len(cur)
	out := make([]byte, n)
	copy(out, cur)

	var inQuote byte
	i := 0
	for i < n {
		ch := out[i]
		if inQuote != 0 {
			if ch == '\\' && i+1 < n {
				i += 2
				continue
			}
			if ch == inQuote {
				inQuote = 0
			}
			i++
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			i++
			continue
		}

		// Check for a dot selector `.` followed by `[a-zA-Z_][a-zA-Z0-9_]*` and one or more `-[a-zA-Z_][a-zA-Z0-9_]*`
		if ch == '.' && i+1 < n && isIdentStart(out[i+1]) {
			leftRoot := extractLeftChainRoot(out, i)
			j := i + 1
			for j < n && isIdentChar(out[j]) {
				j++
			}
			// Now check if immediately followed by `-[a-zA-Z_]` (no whitespace)
			for j+1 < n && out[j] == '-' && isIdentStart(out[j+1]) {
				segStart := j + 1
				segEnd := segStart
				for segEnd < n && isIdentChar(out[segEnd]) {
					segEnd++
				}
				seg := string(out[segStart:segEnd])
				// Do not rewrite subtraction against a root object variable followed by `.`
				// (e.g. `order.total-order.discount`, `a.x-input.y`, `a.x-b.y` where `b.` is a root chain).
				if segEnd < n && out[segEnd] == '.' && (seg == leftRoot || isWellKnownRootIdent(seg) || hasStandaloneRootSelector(cur, seg)) {
					break
				}
				out[j] = '_'
				hadHyphen = true
				j = segEnd
			}
			i = j
			continue
		}
		i++
	}
	return string(out), hadAtAttr, hadHyphen
}

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentChar(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9')
}

func isWellKnownRootIdent(seg string) bool {
	switch seg {
	case "input", "response", "payload", "doc", "vars":
		return true
	default:
		return false
	}
}

// extractLeftChainRoot walks backwards across `ident.ident` before dotIdx and returns the leftmost identifier.
func extractLeftChainRoot(buf []byte, dotIdx int) string {
	pos := dotIdx
	var root string
	for pos > 0 {
		end := pos
		// Skip optional `]` index bracket before `.`
		if buf[end-1] == ']' {
			depth := 1
			end -= 2
			for end >= 0 && depth > 0 {
				if buf[end] == ']' {
					depth++
				} else if buf[end] == '[' {
					depth--
				}
				end--
			}
			end++
		}
		start := end
		for start > 0 && isIdentChar(buf[start-1]) {
			start--
		}
		if start == end || !isIdentStart(buf[start]) {
			break
		}
		root = string(buf[start:end])
		if start > 0 && buf[start-1] == '.' {
			pos = start - 1
			continue
		}
		break
	}
	return root
}

// hasStandaloneRootSelector reports whether `ident.` appears anywhere in expr outside string literals
// as a root identifier (not preceded by `.`, `-`, or another identifier character).
func hasStandaloneRootSelector(expr string, ident string) bool {
	if ident == "" {
		return false
	}
	n := len(expr)
	m := len(ident)
	var inQuote byte
	for i := 0; i < n; i++ {
		ch := expr[i]
		if inQuote != 0 {
			if ch == '\\' && i+1 < n {
				i++
				continue
			}
			if ch == inQuote {
				inQuote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			continue
		}
		if i+m < n && expr[i:i+m] == ident && expr[i+m] == '.' {
			if i == 0 || (!isIdentChar(expr[i-1]) && expr[i-1] != '.' && expr[i-1] != '-') {
				return true
			}
		}
	}
	return false
}

type flexibleStringMap struct {
	traits.Mapper
	raw map[string]any
}

func (m *flexibleStringMap) Find(key ref.Val) (ref.Val, bool) {
	if val, found := m.Mapper.Find(key); found {
		return val, true
	}
	// Support [0] indexing on single-occurrence XML element maps (where XSD maxOccurs > 1 but XML instance has 1 element)
	if intKey, ok := key.(types.Int); ok {
		if intKey == 0 {
			return m, true
		}
		return nil, false
	}
	if strKey, ok := key.(types.String); ok {
		k := string(strKey)
		// XML text content aliases: `.Value`, `.text`, `._text`, `#text` -> `value`
		if k == "Value" || k == "text" || k == "_text" || k == "#text" {
			if val, found := m.Mapper.Find(types.String("value")); found {
				return val, true
			}
		}
		// XML attribute alias: `LocationCode` -> `@LocationCode`
		if !strings.HasPrefix(k, "@") {
			if val, found := m.Mapper.Find(types.String("@" + k)); found {
				return val, true
			}
		} else {
			bare := strings.TrimPrefix(k, "@")
			if val, found := m.Mapper.Find(types.String(bare)); found {
				return val, true
			}
		}
		// First-letter case-insensitive lookup (e.g. `Soapui` <-> `soapui`, `EncodingType` <-> `encodingType`, `CatalogSearchRQ` <-> `catalogSearchRQ`)
		if len(k) > 0 {
			lowerFirst := strings.ToLower(k[:1]) + k[1:]
			if lowerFirst != k {
				if val, found := m.Mapper.Find(types.String(lowerFirst)); found {
					return val, true
				}
				if val, found := m.Mapper.Find(types.String("@" + lowerFirst)); found {
					return val, true
				}
			}
			upperFirst := strings.ToUpper(k[:1]) + k[1:]
			if upperFirst != k {
				if val, found := m.Mapper.Find(types.String(upperFirst)); found {
					return val, true
				}
				if val, found := m.Mapper.Find(types.String("@" + upperFirst)); found {
					return val, true
				}
			}
		}
		if strings.Contains(k, "_") {
			// 1. Check hyphenated equivalent (e.g. `Soapui_version` -> `Soapui-version` or `soapui-version`)
			kebab := strings.ReplaceAll(k, "_", "-")
			if val, found := m.Mapper.Find(types.String(kebab)); found {
				return val, true
			}
			if len(kebab) > 0 {
				lowerKebab := strings.ToLower(kebab[:1]) + kebab[1:]
				if val, found := m.Mapper.Find(types.String(lowerKebab)); found {
					return val, true
				}
				upperKebab := strings.ToUpper(kebab[:1]) + kebab[1:]
				if val, found := m.Mapper.Find(types.String(upperKebab)); found {
					return val, true
				}
			}
			// 2. Check lowerCamelCase equivalent (e.g. `soapui_version` -> `soapuiVersion`)
			if val, found := m.Mapper.Find(types.String(toLowerCamelCaseKey(k))); found {
				return val, true
			}
		} else {
			snake := toSnakeCaseKey(k)
			if snake != k {
				if val, found := m.Mapper.Find(types.String(snake)); found {
					return val, true
				}
				kebab := strings.ReplaceAll(snake, "_", "-")
				if val, found := m.Mapper.Find(types.String(kebab)); found {
					return val, true
				}
			}
		}
	}
	return nil, false
}

func (m *flexibleStringMap) Get(key ref.Val) ref.Val {
	if val, found := m.Find(key); found {
		return val
	}
	if intKey, ok := key.(types.Int); ok && intKey != 0 {
		return types.NewErr("index out of bounds: %d (single element)", intKey)
	}
	return m.Mapper.Get(key)
}

func (m *flexibleStringMap) Contains(key ref.Val) ref.Val {
	if _, found := m.Find(key); found {
		return types.True
	}
	return m.Mapper.Contains(key)
}

// NumericNormalizingAdapter wraps types.DefaultTypeAdapter to support json.Number
// and map/slice recursions cleanly.
type NumericNormalizingAdapter struct {
	types.Adapter
}

var defaultNumericAdapter = &NumericNormalizingAdapter{
	Adapter: types.DefaultTypeAdapter,
}

// NewNumericNormalizingAdapter constructs an adapter wrapping types.DefaultTypeAdapter.
func NewNumericNormalizingAdapter() types.Adapter {
	return defaultNumericAdapter
}

// WrapVariables converts top-level map[string]any, []any, and json.Number entries in an evaluation variable map
// into `ref.Val` instances via `NumericNormalizingAdapter` so `flexibleStringMap` (case, snake_case,
// camelCase, and hyphenated XML/JSON key resolution) is active at the root object level as well as nested levels.
func WrapVariables(vars map[string]any) map[string]any {
	wrapped := make(map[string]any, len(vars))
	for k, v := range vars {
		switch v.(type) {
		case map[string]any, []any, json.Number:
			wrapped[k] = defaultNumericAdapter.NativeToValue(v)
		default:
			wrapped[k] = v
		}
	}
	return wrapped
}

// NativeToValue implements types.Adapter.
func (a *NumericNormalizingAdapter) NativeToValue(value any) ref.Val {
	if value == nil {
		return types.NullValue
	}
	switch v := value.(type) {
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return types.Int(i)
		}
		if f, err := v.Float64(); err == nil {
			return types.Double(f)
		}
	case map[string]any:
		return &flexibleStringMap{
			Mapper: types.NewStringInterfaceMap(a, v),
			raw:    v,
		}
	case []any:
		return types.NewDynamicList(a, v)
	}
	return a.Adapter.NativeToValue(value)
}

func toFloat64Val(val ref.Val) (float64, bool) {
	switch v := val.(type) {
	case types.Double:
		return float64(v), true
	case types.Int:
		return float64(v), true
	case types.Uint:
		return float64(v), true
	case types.String:
		if f, err := strconv.ParseFloat(string(v), 64); err == nil {
			return f, true
		}
	}
	return 0, false
}

type mixedArithmeticCall struct {
	interpreter.InterpretableCall
	fn string
}

func (m *mixedArithmeticCall) Exec(frame *interpreter.ExecutionFrame) ref.Val {
	res := m.InterpretableCall.Exec(frame)
	if !types.IsError(res) {
		return res
	}
	errStr := res.(*types.Err).String()
	if !strings.Contains(errStr, "no such overload") {
		return res
	}

	args := m.Args()
	if len(args) != 2 {
		return res
	}

	lhs := args[0].Exec(frame)
	if types.IsError(lhs) {
		return lhs
	}
	rhs := args[1].Exec(frame)
	if types.IsError(rhs) {
		return rhs
	}

	f1, ok1 := toFloat64Val(lhs)
	f2, ok2 := toFloat64Val(rhs)
	if !ok1 || !ok2 {
		return res
	}

	var result float64
	switch m.fn {
	case operators.Add:
		result = f1 + f2
	case operators.Subtract:
		result = f1 - f2
	case operators.Multiply:
		result = f1 * f2
	case operators.Divide:
		if f2 == 0 {
			return types.NewErr("division by zero")
		}
		result = f1 / f2
	case operators.Modulo:
		if int64(f2) == 0 {
			return types.NewErr("modulus by zero")
		}
		return types.Int(int64(f1) % int64(f2))
	default:
		return res
	}

	// If either operand has a fractional part, the calculation is floating point
	if f1 != math.Floor(f1) || f2 != math.Floor(f2) {
		return types.Double(result)
	}
	// If the result has a fractional part (e.g. from division), return Double
	if result != math.Floor(result) || math.IsNaN(result) || math.IsInf(result, 0) {
		return types.Double(result)
	}
	// If both were whole numbers and at least one is Int (e.g. vars.pageIndex + 1), return Int
	_, lIsInt := lhs.(types.Int)
	_, rIsInt := rhs.(types.Int)
	if lIsInt || rIsInt {
		return types.Int(int64(result))
	}
	return types.Double(result)
}

func decorateMixedArithmetic(i interpreter.InterpretableV2) (interpreter.InterpretableV2, error) {
	call, ok := i.(interpreter.InterpretableCall)
	if !ok {
		return i, nil
	}
	fn := call.Function()
	if fn == operators.Add || fn == operators.Subtract || fn == operators.Multiply || fn == operators.Divide || fn == operators.Modulo {
		if len(call.Args()) == 2 {
			return &mixedArithmeticCall{
				InterpretableCall: call,
				fn:                fn,
			}, nil
		}
	}
	return i, nil
}

// MixedArithmeticLib is a CEL library that transparently supports arithmetic between mixed numeric
// types (e.g. Double + Int, Int * Double) which standard CEL rejects with "no such overload".
type MixedArithmeticLib struct{}

func (MixedArithmeticLib) CompileOptions() []cel.EnvOption {
	return []cel.EnvOption{}
}

func (MixedArithmeticLib) ProgramOptions() []cel.ProgramOption {
	return []cel.ProgramOption{
		cel.CustomDecoratorV2(decorateMixedArithmetic),
	}
}

// translateDateLayout converts common date/time format tokens (e.g. YYYY-MM-DD) to Go's reference layout.
func translateDateLayout(layout string) string {
	r := strings.NewReplacer(
		"YYYY", "2006",
		"YY", "06",
		"MM", "01",
		"DD", "02",
		"HH", "15",
		"mm", "04",
		"ss", "05",
		"SSS", "000",
	)
	return r.Replace(layout)
}

func randomIntInRange(minVal, maxVal int64) int64 {
	if maxVal <= minVal {
		return minVal
	}
	diff := maxVal - minVal + 1
	n, err := crand.Int(crand.Reader, big.NewInt(diff))
	if err != nil {
		return minVal
	}
	return minVal + n.Int64()
}

// GenerateUUIDv4 produces a standard RFC 4122 Version 4 UUID string.
func GenerateUUIDv4() string {
	var u [16]byte
	_, _ = crand.Read(u[:])
	u[6] = (u[6] & 0x0f) | 0x40 // Version 4
	u[8] = (u[8] & 0x3f) | 0x80 // Variant RFC 4122
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:])
}

// ComputeMod11 computes the Modulo-11 check digit right-to-left using cycling weights [minWeight..maxWeight].
// Defaults (2, 9) match Brazilian SEFAZ NF-e / NFC-e / CT-e / MDF-e 43->44-digit Chave de Acesso.
func ComputeMod11(digits string, minWeight, maxWeight int) (string, error) {
	clean := strings.TrimSpace(digits)
	if clean == "" {
		return "", fmt.Errorf("mod11: digit string cannot be empty")
	}
	if minWeight <= 0 {
		minWeight = 2
	}
	if maxWeight < minWeight {
		maxWeight = 9
	}
	sum := 0
	weight := minWeight
	for i := len(clean) - 1; i >= 0; i-- {
		ch := clean[i]
		if ch < '0' || ch > '9' {
			return "", fmt.Errorf("mod11: non-digit character %q at index %d", ch, i)
		}
		sum += int(ch-'0') * weight
		weight++
		if weight > maxWeight {
			weight = minWeight
		}
	}
	rem := sum % 11
	if rem < 2 {
		return "0", nil
	}
	return strconv.Itoa(11 - rem), nil
}

// GetCustomCELOptions returns standard extension libraries, the numeric normalizing type adapter,
// and dynamic helpers (now, datetime.now, uuid, randomInt, randomLetters, format, addDays, addHours, addMinutes).
func GetCustomCELOptions() []cel.EnvOption {
	opts := []cel.EnvOption{
		cel.CustomTypeAdapter(NewNumericNormalizingAdapter()),
	}
	return append(opts, GetCustomCELFunctionOptions()...)
}

// GetCustomCELFunctionOptions returns all custom CEL functions, libraries, and cross-type numeric
// comparison options WITHOUT overriding the environment's TypeAdapter (used by ProtoEvaluator so
// cel.Types(proto.Message) retains its Protobuf TypeRegistry adapter).
func GetCustomCELFunctionOptions() []cel.EnvOption {
	nowBinding := func(values ...ref.Val) ref.Val {
		return types.Timestamp{Time: time.Now().UTC()}
	}

	addDaysBinding := func(lhs, rhs ref.Val) ref.Val {
		tVal, ok := lhs.(types.Timestamp)
		if !ok {
			return types.NewErr("invalid timestamp for addDays")
		}
		days, ok := rhs.(types.Int)
		if !ok {
			return types.NewErr("invalid int for addDays")
		}
		return types.Timestamp{Time: tVal.Time.AddDate(0, 0, int(days))}
	}

	addHoursBinding := func(lhs, rhs ref.Val) ref.Val {
		tVal, ok := lhs.(types.Timestamp)
		if !ok {
			return types.NewErr("invalid timestamp for addHours")
		}
		hours, ok := rhs.(types.Int)
		if !ok {
			return types.NewErr("invalid int for addHours")
		}
		return types.Timestamp{Time: tVal.Time.Add(time.Duration(hours) * time.Hour)}
	}

	addMinutesBinding := func(lhs, rhs ref.Val) ref.Val {
		tVal, ok := lhs.(types.Timestamp)
		if !ok {
			return types.NewErr("invalid timestamp for addMinutes")
		}
		minutes, ok := rhs.(types.Int)
		if !ok {
			return types.NewErr("invalid int for addMinutes")
		}
		return types.Timestamp{Time: tVal.Time.Add(time.Duration(minutes) * time.Minute)}
	}

	formatBinding := func(lhs, rhs ref.Val) ref.Val {
		tVal, ok := lhs.(types.Timestamp)
		if !ok {
			return types.NewErr("invalid timestamp for format")
		}
		layout, ok := rhs.(types.String)
		if !ok {
			return types.NewErr("invalid string layout for format")
		}
		goLayout := translateDateLayout(string(layout))
		return types.String(tVal.Time.Format(goLayout))
	}

	return []cel.EnvOption{
		cel.CrossTypeNumericComparisons(true),
		cel.Lib(MixedArithmeticLib{}),
		ext.Strings(),
		ext.Math(),
		ext.Encoders(),
		cel.Function("now",
			cel.Overload("now_void", []*cel.Type{}, cel.TimestampType, cel.FunctionBinding(nowBinding)),
		),
		cel.Function("datetime.now",
			cel.Overload("datetime_now_void", []*cel.Type{}, cel.TimestampType, cel.FunctionBinding(nowBinding)),
		),
		cel.Function("datetime.Now",
			cel.Overload("datetime_Now_void", []*cel.Type{}, cel.TimestampType, cel.FunctionBinding(nowBinding)),
		),
		cel.Function("addDays",
			cel.MemberOverload("timestamp_add_days", []*cel.Type{cel.TimestampType, cel.IntType}, cel.TimestampType, cel.BinaryBinding(addDaysBinding)),
		),
		cel.Function("AddDays",
			cel.MemberOverload("timestamp_AddDays", []*cel.Type{cel.TimestampType, cel.IntType}, cel.TimestampType, cel.BinaryBinding(addDaysBinding)),
		),
		cel.Function("addHours",
			cel.MemberOverload("timestamp_add_hours", []*cel.Type{cel.TimestampType, cel.IntType}, cel.TimestampType, cel.BinaryBinding(addHoursBinding)),
		),
		cel.Function("AddHours",
			cel.MemberOverload("timestamp_AddHours", []*cel.Type{cel.TimestampType, cel.IntType}, cel.TimestampType, cel.BinaryBinding(addHoursBinding)),
		),
		cel.Function("addMinutes",
			cel.MemberOverload("timestamp_add_minutes", []*cel.Type{cel.TimestampType, cel.IntType}, cel.TimestampType, cel.BinaryBinding(addMinutesBinding)),
		),
		cel.Function("AddMinutes",
			cel.MemberOverload("timestamp_AddMinutes", []*cel.Type{cel.TimestampType, cel.IntType}, cel.TimestampType, cel.BinaryBinding(addMinutesBinding)),
		),
		cel.Function("format",
			cel.MemberOverload("timestamp_format", []*cel.Type{cel.TimestampType, cel.StringType}, cel.StringType, cel.BinaryBinding(formatBinding)),
		),
		cel.Function("Format",
			cel.MemberOverload("timestamp_Format", []*cel.Type{cel.TimestampType, cel.StringType}, cel.StringType, cel.BinaryBinding(formatBinding)),
		),
		cel.Function("uuid",
			cel.Overload("uuid_void", []*cel.Type{}, cel.StringType, cel.FunctionBinding(func(values ...ref.Val) ref.Val {
				return types.String(GenerateUUIDv4())
			})),
		),
		cel.Function("randomInt",
			cel.Overload("random_int_min_max", []*cel.Type{cel.IntType, cel.IntType}, cel.IntType, cel.BinaryBinding(func(lhs, rhs ref.Val) ref.Val {
				minVal := int64(lhs.(types.Int))
				maxVal := int64(rhs.(types.Int))
				return types.Int(randomIntInRange(minVal, maxVal))
			})),
		),
		cel.Function("randomLetters",
			cel.Overload("random_letters_len", []*cel.Type{cel.IntType}, cel.StringType, cel.UnaryBinding(func(val ref.Val) ref.Val {
				l := int(val.(types.Int))
				if l <= 0 {
					return types.String("")
				}
				letters := "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
				b := make([]byte, l)
				for i := range b {
					b[i] = letters[randomIntInRange(0, 25)]
				}
				return types.String(string(b))
			})),
		),
		cel.Function("mod11",
			cel.Overload("mod11_string", []*cel.Type{cel.StringType}, cel.StringType, cel.UnaryBinding(func(val ref.Val) ref.Val {
				dv, err := ComputeMod11(string(val.(types.String)), 2, 9)
				if err != nil {
					return types.NewErr("%s", err.Error())
				}
				return types.String(dv)
			})),
			cel.Overload("mod11_string_weights", []*cel.Type{cel.StringType, cel.IntType, cel.IntType}, cel.StringType, cel.FunctionBinding(func(values ...ref.Val) ref.Val {
				if len(values) != 3 {
					return types.NewErr("mod11 expects 1 or 3 arguments")
				}
				dv, err := ComputeMod11(string(values[0].(types.String)), int(values[1].(types.Int)), int(values[2].(types.Int)))
				if err != nil {
					return types.NewErr("%s", err.Error())
				}
				return types.String(dv)
			})),
		),
	}
}
