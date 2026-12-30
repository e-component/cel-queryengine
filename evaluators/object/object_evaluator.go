package objecteval

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
	"cel.dev/cel-go/interpreter"
	"github.com/e-component/cel-queryengine/celext"
	"github.com/e-component/cel-queryengine/celunwrap"
)

var (
	timeType       = reflect.TypeOf(time.Time{})
	durationType   = reflect.TypeOf(time.Duration(0))
	jsonNumberType = reflect.TypeOf(json.Number(""))
)

func populateStructFields(t reflect.Type, prefixIndex []int, meta *structTypeMetadata) {
	numField := t.NumField()
	for i := 0; i < numField; i++ {
		sf := t.Field(i)
		if !sf.IsExported() {
			continue
		}

		idxPath := make([]int, len(prefixIndex)+1)
		copy(idxPath, prefixIndex)
		idxPath[len(prefixIndex)] = i

		ft := sf.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if sf.Anonymous && ft.Kind() == reflect.Struct && ft != timeType {
			populateStructFields(ft, idxPath, meta)
		}

		canonical := sf.Name
		if jsonTag := parseTagName(sf.Tag.Get("json")); jsonTag != "" && jsonTag != "-" {
			canonical = jsonTag
		}
		if celTag := parseTagName(sf.Tag.Get("cel")); celTag != "" && celTag != "-" {
			canonical = celTag
		}
		meta.canonicalNames = append(meta.canonicalNames, canonical)

		registerAlias := func(alias string) {
			if alias == "" || alias == "-" {
				return
			}
			if _, exists := meta.fieldIndexByAlias[alias]; !exists {
				meta.fieldIndexByAlias[alias] = idxPath
			}
			lowerFirst := strings.ToLower(alias[:1]) + alias[1:]
			if _, exists := meta.fieldIndexByAlias[lowerFirst]; !exists {
				meta.fieldIndexByAlias[lowerFirst] = idxPath
			}
			upperFirst := strings.ToUpper(alias[:1]) + alias[1:]
			if _, exists := meta.fieldIndexByAlias[upperFirst]; !exists {
				meta.fieldIndexByAlias[upperFirst] = idxPath
			}
			snake := toSnakeCase(alias)
			if _, exists := meta.fieldIndexByAlias[snake]; !exists {
				meta.fieldIndexByAlias[snake] = idxPath
			}
			camel := toLowerCamelCase(snake)
			if _, exists := meta.fieldIndexByAlias[camel]; !exists {
				meta.fieldIndexByAlias[camel] = idxPath
			}
			lowerAll := strings.ToLower(alias)
			if _, exists := meta.fieldIndexByAlias[lowerAll]; !exists {
				meta.fieldIndexByAlias[lowerAll] = idxPath
			}
		}

		registerAlias(sf.Name)
		if jsonTag := parseTagName(sf.Tag.Get("json")); jsonTag != "" {
			registerAlias(jsonTag)
			if strings.Contains(jsonTag, "-") {
				registerAlias(strings.ReplaceAll(jsonTag, "-", "_"))
			}
		}
		if celTag := parseTagName(sf.Tag.Get("cel")); celTag != "" {
			registerAlias(celTag)
		}
		if gormTag := parseGormColumn(sf.Tag.Get("gorm")); gormTag != "" {
			registerAlias(gormTag)
		}
	}
}

func parseTagName(tag string) string {
	if tag == "" {
		return ""
	}
	if idx := strings.IndexByte(tag, ','); idx >= 0 {
		return strings.TrimSpace(tag[:idx])
	}
	return strings.TrimSpace(tag)
}

func parseGormColumn(tag string) string {
	for _, part := range strings.Split(tag, ";") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(strings.ToLower(part), "column:") {
			return strings.TrimSpace(part[len("column:"):])
		}
	}
	return ""
}

func toSnakeCase(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 4)
	for i, r := range s {
		if r >= 'A' && r <= 'Z' {
			if i > 0 && s[i-1] != '_' && !(s[i-1] >= 'A' && s[i-1] <= 'Z') {
				b.WriteByte('_')
			}
			b.WriteRune(r + ('a' - 'A'))
		} else if r == '-' {
			b.WriteByte('_')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func toLowerCamelCase(s string) string {
	if !strings.Contains(s, "_") {
		if len(s) > 0 {
			return strings.ToLower(s[:1]) + s[1:]
		}
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	prevUnderscore := false
	for i, r := range s {
		if r == '_' {
			prevUnderscore = true
			continue
		}
		if i == 0 {
			if r >= 'A' && r <= 'Z' {
				r += 'a' - 'A'
			}
			b.WriteRune(r)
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

// ObjectRefAdapter adapts arbitrary Go structs, pointers, typed slices, and typed maps into
// zero-serialization CEL ref.Val traits.Mapper and traits.Lister instances.
type ObjectRefAdapter struct {
	base types.Adapter
}

// NewObjectRefAdapter creates a reflection-backed CEL type adapter for native Go object graphs.
func NewObjectRefAdapter() *ObjectRefAdapter {
	return &ObjectRefAdapter{
		base: celext.NewNumericNormalizingAdapter(),
	}
}

// DefaultObjectAdapter is the shared zero-serialization object graph adapter.
var DefaultObjectAdapter = NewObjectRefAdapter()

// NativeToValue implements types.Adapter for native Go structs, slices, maps, and primitives.
func (a *ObjectRefAdapter) NativeToValue(value any) ref.Val {
	if value == nil {
		return NullSafeValue
	}
	if rv, ok := value.(ref.Val); ok {
		return rv
	}

	switch v := value.(type) {
	case bool:
		return types.Bool(v)
	case int:
		return types.Int(v)
	case int8:
		return types.Int(v)
	case int16:
		return types.Int(v)
	case int32:
		return types.Int(v)
	case int64:
		return types.Int(v)
	case uint:
		return types.Uint(v)
	case uint8:
		return types.Uint(v)
	case uint16:
		return types.Uint(v)
	case uint32:
		return types.Uint(v)
	case uint64:
		return types.Uint(v)
	case float32:
		return types.Double(v)
	case float64:
		return types.Double(v)
	case string:
		return types.String(v)
	case json.Number:
		s := string(v)
		if !strings.ContainsAny(s, ".eE") {
			if iv, err := v.Int64(); err == nil {
				return types.Int(iv)
			}
			if uv, err := strconv.ParseUint(s, 10, 64); err == nil {
				return types.Uint(uv)
			}
		}
		if fv, err := v.Float64(); err == nil {
			if fv == float64(int64(fv)) && fv >= -9007199254740991 && fv <= 9007199254740991 {
				return types.Int(int64(fv))
			}
			return types.Double(fv)
		}
		return types.String(s)
	case []byte:
		return types.Bytes(v)
	case time.Time:
		return types.Timestamp{Time: v}
	case *time.Time:
		if v == nil {
			return NullSafeValue
		}
		return types.Timestamp{Time: *v}
	case time.Duration:
		return types.Duration{Duration: v}
	}

	rv := reflect.ValueOf(value)
	return a.reflectValueToCel(rv)
}

func (a *ObjectRefAdapter) reflectValueToCel(rv reflect.Value) ref.Val {
	for rv.IsValid() && (rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface) {
		if rv.IsNil() {
			return NullSafeValue
		}
		rv = rv.Elem()
	}
	if !rv.IsValid() {
		return NullSafeValue
	}

	if rv.Type() == timeType {
		return types.Timestamp{Time: rv.Interface().(time.Time)}
	}
	if rv.Type() == durationType {
		return types.Duration{Duration: time.Duration(rv.Int())}
	}
	if rv.Type() == jsonNumberType {
		return a.NativeToValue(json.Number(rv.String()))
	}

	switch rv.Kind() {
	case reflect.Bool:
		return types.Bool(rv.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return types.Int(rv.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return types.Uint(rv.Uint())
	case reflect.Float32, reflect.Float64:
		return types.Double(rv.Float())
	case reflect.String:
		return types.String(rv.String())
	case reflect.Struct:
		meta, err := getStructMetadata(rv.Type())
		if err != nil {
			return types.NewErr("%s", err.Error())
		}
		return &reflectedStructMap{
			adapter: a,
			val:     rv,
			meta:    meta,
		}
	case reflect.Slice, reflect.Array:
		if rv.Type().Elem().Kind() == reflect.Uint8 {
			return types.Bytes(rv.Bytes())
		}
		return &reflectedSliceList{
			adapter: a,
			val:     rv,
		}
	case reflect.Map:
		return &reflectedMapWrapper{
			adapter: a,
			val:     rv,
		}
	default:
		return a.base.NativeToValue(rv.Interface())
	}
}

// reflectedStructMap implements traits.Mapper over a Go reflect.Value of Kind == Struct without JSON serialization.
type reflectedStructMap struct {
	adapter *ObjectRefAdapter
	val     reflect.Value
	meta    *structTypeMetadata
}

func (m *reflectedStructMap) ConvertToNative(typeDesc reflect.Type) (any, error) {
	if m.val.Type().AssignableTo(typeDesc) {
		return m.val.Interface(), nil
	}
	if m.val.CanAddr() && m.val.Addr().Type().AssignableTo(typeDesc) {
		return m.val.Addr().Interface(), nil
	}
	if typeDesc == reflect.TypeOf(map[string]any{}) || typeDesc.Kind() == reflect.Interface {
		out := make(map[string]any, len(m.meta.canonicalNames))
		for _, name := range m.meta.canonicalNames {
			if v, ok := m.Find(types.String(name)); ok && v != types.NullValue && v != NullSafeValue {
				out[name] = celunwrap.Unwrap(v)
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("cannot convert reflected struct %v to %v", m.val.Type(), typeDesc)
}

func (m *reflectedStructMap) ConvertToType(typeVal ref.Type) ref.Val {
	switch typeVal {
	case types.MapType:
		return m
	case types.TypeType:
		return types.MapType
	default:
		return types.NewErr("type conversion error from struct %v to %v", m.val.Type(), typeVal)
	}
}

func (m *reflectedStructMap) Equal(other ref.Val) ref.Val {
	if other == types.NullValue || other == NullSafeValue {
		return types.False
	}
	if o, ok := other.(*reflectedStructMap); ok {
		return types.Bool(reflect.DeepEqual(m.val.Interface(), o.val.Interface()))
	}
	return types.False
}

func (m *reflectedStructMap) Type() ref.Type { return types.MapType }
func (m *reflectedStructMap) Value() any     { return m.val.Interface() }

// Find resolves a struct field by alias.
// Note on Null-Safe Navigation vs. `has(...)`:
// - `has(order.notes)` calls `Find("notes")` and checks the boolean `found` return value.
// - Direct navigation `order.customer.address.city` calls `Get("customer")` -> `Get("address")` -> `Get("city")`.
func (m *reflectedStructMap) Find(key ref.Val) (ref.Val, bool) {
	strKey, ok := key.(types.String)
	if !ok || m.meta == nil {
		return nil, false
	}
	val, isPresent, fieldExists := m.resolveField(string(strKey))
	if !fieldExists || !isPresent {
		return nil, false
	}
	return val, true
}

func (m *reflectedStructMap) Get(key ref.Val) ref.Val {
	strKey, ok := key.(types.String)
	if !ok || m.meta == nil {
		return types.NewErr("no such key: %v", key)
	}
	val, isPresent, fieldExists := m.resolveField(string(strKey))
	if !fieldExists {
		return types.NewErr("no such key: %v on struct %s", key, m.val.Type().Name())
	}
	if !isPresent {
		// Null-Safe Navigation: return NullSafeValue so chained accesses (`order.customer.address.city == "SP"`)
		// propagate null cleanly instead of panicking or throwing a missing-key error!
		return NullSafeValue
	}
	return val
}

func (m *reflectedStructMap) resolveField(k string) (val ref.Val, isPresent bool, fieldExists bool) {
	idxPath, found := m.meta.fieldIndexByAlias[k]
	if !found {
		idxPath, found = m.meta.fieldIndexByAlias[strings.ToLower(k)]
	}
	if !found {
		return nil, false, false
	}

	curr := m.val
	for _, idx := range idxPath {
		for curr.Kind() == reflect.Pointer {
			if curr.IsNil() {
				return NullSafeValue, false, true
			}
			curr = curr.Elem()
		}
		if curr.Kind() != reflect.Struct {
			return NullSafeValue, false, true
		}
		curr = curr.Field(idx)
	}

	if (curr.Kind() == reflect.Pointer || curr.Kind() == reflect.Interface || curr.Kind() == reflect.Slice || curr.Kind() == reflect.Map) && curr.IsNil() {
		return NullSafeValue, false, true
	}

	return m.adapter.reflectValueToCel(curr), true, true
}

func (m *reflectedStructMap) Contains(key ref.Val) ref.Val {
	_, found := m.Find(key)
	return types.Bool(found)
}

func (m *reflectedStructMap) Size() ref.Val {
	if m.meta == nil {
		return types.Int(0)
	}
	return types.Int(len(m.meta.canonicalNames))
}

func (m *reflectedStructMap) Iterator() traits.Iterator {
	var names []string
	if m.meta != nil {
		names = m.meta.canonicalNames
	}
	return &structFieldIterator{
		names: names,
		idx:   0,
	}
}

type structFieldIterator struct {
	names []string
	idx   int
}

func (it *structFieldIterator) ConvertToNative(typeDesc reflect.Type) (any, error) {
	return nil, fmt.Errorf("iterator cannot be converted to native")
}
func (it *structFieldIterator) ConvertToType(typeVal ref.Type) ref.Val {
	return types.NewErr("cannot convert iterator")
}
func (it *structFieldIterator) Equal(other ref.Val) ref.Val { return types.False }
func (it *structFieldIterator) Type() ref.Type              { return types.IteratorType }
func (it *structFieldIterator) Value() any                  { return nil }
func (it *structFieldIterator) HasNext() ref.Val            { return types.Bool(it.idx < len(it.names)) }
func (it *structFieldIterator) Next() ref.Val {
	if it.idx >= len(it.names) {
		return types.NullValue
	}
	n := it.names[it.idx]
	it.idx++
	return types.String(n)
}

// reflectedSliceList implements traits.Lister over any typed Go slice or array (e.g. []Order, []*Item).
type reflectedSliceList struct {
	adapter *ObjectRefAdapter
	val     reflect.Value
}

func (l *reflectedSliceList) ConvertToNative(typeDesc reflect.Type) (any, error) {
	if l.val.Type().AssignableTo(typeDesc) {
		return l.val.Interface(), nil
	}
	n := l.val.Len()
	out := make([]any, n)
	for i := 0; i < n; i++ {
		out[i] = celunwrap.Unwrap(l.adapter.reflectValueToCel(l.val.Index(i)))
	}
	return out, nil
}

func (l *reflectedSliceList) ConvertToType(typeVal ref.Type) ref.Val {
	switch typeVal {
	case types.ListType:
		return l
	case types.TypeType:
		return types.ListType
	default:
		return types.NewErr("cannot convert slice list to %v", typeVal)
	}
}

func (l *reflectedSliceList) Equal(other ref.Val) ref.Val {
	o, ok := other.(traits.Lister)
	if !ok {
		return types.False
	}
	if l.Size() != o.Size() {
		return types.False
	}
	n := l.val.Len()
	for i := 0; i < n; i++ {
		if l.Get(types.Int(i)).Equal(o.Get(types.Int(i))) != types.True {
			return types.False
		}
	}
	return types.True
}

func (l *reflectedSliceList) Type() ref.Type { return types.ListType }
func (l *reflectedSliceList) Value() any     { return l.val.Interface() }
func (l *reflectedSliceList) Size() ref.Val  { return types.Int(l.val.Len()) }

func (l *reflectedSliceList) Get(index ref.Val) ref.Val {
	i, ok := index.(types.Int)
	if !ok {
		return types.NewErr("list index must be int, got %v", index.Type())
	}
	idx := int(i)
	if idx < 0 || idx >= l.val.Len() {
		return types.NewErr("index %d out of bounds [0, %d)", idx, l.val.Len())
	}
	return l.adapter.reflectValueToCel(l.val.Index(idx))
}

func (l *reflectedSliceList) Contains(elem ref.Val) ref.Val {
	n := l.val.Len()
	for i := 0; i < n; i++ {
		itemVal := l.adapter.reflectValueToCel(l.val.Index(i))
		if itemVal.Equal(elem) == types.True {
			return types.True
		}
	}
	return types.False
}

func (l *reflectedSliceList) Add(other ref.Val) ref.Val {
	o, ok := other.(traits.Lister)
	if !ok {
		return types.NewErr("cannot concatenate list with %v", other.Type())
	}
	n1 := l.val.Len()
	n2 := int(o.Size().(types.Int))
	combined := make([]ref.Val, 0, n1+n2)
	for i := 0; i < n1; i++ {
		combined = append(combined, l.Get(types.Int(i)))
	}
	for i := 0; i < n2; i++ {
		combined = append(combined, o.Get(types.Int(i)))
	}
	return types.NewRefValList(l.adapter, combined)
}

func (l *reflectedSliceList) Iterator() traits.Iterator {
	return &sliceListIterator{
		list: l,
		idx:  0,
		len:  l.val.Len(),
	}
}

type sliceListIterator struct {
	list *reflectedSliceList
	idx  int
	len  int
}

func (it *sliceListIterator) ConvertToNative(typeDesc reflect.Type) (any, error) {
	return nil, fmt.Errorf("iterator cannot be converted to native")
}
func (it *sliceListIterator) ConvertToType(typeVal ref.Type) ref.Val {
	return types.NewErr("cannot convert iterator")
}
func (it *sliceListIterator) Equal(other ref.Val) ref.Val { return types.False }
func (it *sliceListIterator) Type() ref.Type              { return types.IteratorType }
func (it *sliceListIterator) Value() any                  { return nil }
func (it *sliceListIterator) HasNext() ref.Val            { return types.Bool(it.idx < it.len) }
func (it *sliceListIterator) Next() ref.Val {
	if it.idx >= it.len {
		return types.NullValue
	}
	v := it.list.Get(types.Int(it.idx))
	it.idx++
	return v
}

// reflectedMapWrapper implements traits.Mapper over typed Go maps (e.g. map[string]string, map[string]Order).
type reflectedMapWrapper struct {
	adapter *ObjectRefAdapter
	val     reflect.Value
}

func (m *reflectedMapWrapper) ConvertToNative(typeDesc reflect.Type) (any, error) {
	if m.val.Type().AssignableTo(typeDesc) {
		return m.val.Interface(), nil
	}
	out := make(map[string]any, m.val.Len())
	iter := m.val.MapRange()
	for iter.Next() {
		k := fmt.Sprintf("%v", iter.Key().Interface())
		out[k] = celunwrap.Unwrap(m.adapter.reflectValueToCel(iter.Value()))
	}
	return out, nil
}

func (m *reflectedMapWrapper) ConvertToType(typeVal ref.Type) ref.Val {
	if typeVal == types.MapType {
		return m
	}
	return types.NewErr("cannot convert map to %v", typeVal)
}

func (m *reflectedMapWrapper) Equal(other ref.Val) ref.Val { return types.Bool(false) }
func (m *reflectedMapWrapper) Type() ref.Type              { return types.MapType }
func (m *reflectedMapWrapper) Value() any                  { return m.val.Interface() }
func (m *reflectedMapWrapper) Size() ref.Val               { return types.Int(m.val.Len()) }

func (m *reflectedMapWrapper) Find(key ref.Val) (ref.Val, bool) {
	rawKey := key.Value()
	kv := reflect.ValueOf(rawKey)
	mapKeyType := m.val.Type().Key()
	if kv.IsValid() && kv.Type().ConvertibleTo(mapKeyType) {
		elem := m.val.MapIndex(kv.Convert(mapKeyType))
		if elem.IsValid() {
			return m.adapter.reflectValueToCel(elem), true
		}
	}
	return nil, false
}

func (m *reflectedMapWrapper) Get(key ref.Val) ref.Val {
	if v, ok := m.Find(key); ok {
		return v
	}
	return NullSafeValue
}

func (m *reflectedMapWrapper) Contains(key ref.Val) ref.Val {
	_, ok := m.Find(key)
	return types.Bool(ok)
}

func (m *reflectedMapWrapper) Iterator() traits.Iterator {
	keys := m.val.MapKeys()
	return &mapKeyIterator{
		adapter: m.adapter,
		keys:    keys,
		idx:     0,
	}
}

type mapKeyIterator struct {
	adapter *ObjectRefAdapter
	keys    []reflect.Value
	idx     int
}

func (it *mapKeyIterator) ConvertToNative(typeDesc reflect.Type) (any, error) {
	return nil, fmt.Errorf("iterator cannot be converted to native")
}
func (it *mapKeyIterator) ConvertToType(typeVal ref.Type) ref.Val {
	return types.NewErr("cannot convert iterator")
}
func (it *mapKeyIterator) Equal(other ref.Val) ref.Val { return types.False }
func (it *mapKeyIterator) Type() ref.Type              { return types.IteratorType }
func (it *mapKeyIterator) Value() any                  { return nil }
func (it *mapKeyIterator) HasNext() ref.Val            { return types.Bool(it.idx < len(it.keys)) }
func (it *mapKeyIterator) Next() ref.Val {
	if it.idx >= len(it.keys) {
		return types.NullValue
	}
	k := it.keys[it.idx]
	it.idx++
	return it.adapter.reflectValueToCel(k)
}

// lazyStructActivation implements interpreter.Activation in O(1) without allocating a 40-key map[string]any
// on every evaluation!
type lazyStructActivation struct {
	rootVarName string
	rootVal     ref.Val
	structMap   *reflectedStructMap
	fallbackMap map[string]any
}

func (a *lazyStructActivation) ResolveName(name string) (any, bool) {
	if name == a.rootVarName || name == "payload" || name == "doc" {
		return a.rootVal, true
	}
	if a.structMap != nil {
		val, isPresent, fieldExists := a.structMap.resolveField(name)
		if fieldExists {
			if !isPresent {
				return NullSafeValue, true
			}
			return val, true
		}
		return nil, false
	}
	if a.fallbackMap != nil {
		v, ok := a.fallbackMap[name]
		return v, ok
	}
	return nil, false
}

func (a *lazyStructActivation) Parent() interpreter.Activation {
	return nil
}

// ObjectEvaluator evaluates Google CEL expressions directly against native Go structs, pointers,
// slices, and maps using a Two-Tiered Cache:
// - Tier 1: Bounded LRU AST/Program Cache (`BoundedLRUCache[string, cel.Program]`)
// - Tier 2: Global Structural Type DAG Cache (Cold-Load `sync.Map` + Hot-Load `BoundedLRUCache`)
type ObjectEvaluator struct {
	baseEnvOptions []cel.EnvOption
	baseEnv        *cel.Env
	envCache       *BoundedLRUCache[string, *cel.Env]
	prgCache       *BoundedLRUCache[string, cel.Program]
}

// nullSafeAttrDecorator wraps cel-go's InterpretableAttribute so that non-test (`!has(...)`)
// attribute navigation across a nil struct pointer (`order.customer.address.city`) safely propagates
// types.NullValue instead of failing with `no such key: ...`.
type nullSafeAttrDecorator struct {
	interpreter.InterpretableAttribute
}

func (d *nullSafeAttrDecorator) Exec(frame *interpreter.ExecutionFrame) ref.Val {
	res := d.InterpretableAttribute.Exec(frame)
	if types.IsError(res) {
		errMsg := res.(*types.Err).String()
		if strings.HasPrefix(errMsg, "no such key:") || strings.Contains(errMsg, "no such attribute") {
			return NullSafeValue
		}
	}
	return res
}

type nullSafeNavigationLib struct{}

func (nullSafeNavigationLib) CompileOptions() []cel.EnvOption {
	return nil
}

func (nullSafeNavigationLib) ProgramOptions() []cel.ProgramOption {
	return []cel.ProgramOption{
		cel.CustomDecorator(func(i interpreter.Interpretable) (interpreter.Interpretable, error) {
			if attr, ok := i.(interpreter.InterpretableAttribute); ok {
				return &nullSafeAttrDecorator{InterpretableAttribute: attr}, nil
			}
			return i, nil
		}),
	}
}

// GetObjectCELOptions returns the cel.EnvOption slice that enables zero-serialization Go struct reflection
// (`DefaultObjectAdapter`) and null-safe pointer navigation across any cel.Env.
func GetObjectCELOptions() []cel.EnvOption {
	return []cel.EnvOption{
		cel.CustomTypeAdapter(DefaultObjectAdapter),
		cel.Lib(nullSafeNavigationLib{}),
	}
}

// WrapObjectVariables adapts a map of variables (which may contain native Go structs, pointers, typed slices,
// maps, or time.Time values) so every entry is directly traversable by a cel.Program configured with GetObjectCELOptions().
func WrapObjectVariables(vars map[string]any) map[string]any {
	if len(vars) == 0 {
		return vars
	}
	wrapped := celext.WrapVariables(vars)
	out := make(map[string]any, len(wrapped))
	for k, v := range wrapped {
		if v == nil {
			out[k] = NullSafeValue
			continue
		}
		if _, isRef := v.(ref.Val); isRef {
			out[k] = v
			continue
		}
		rv := reflect.ValueOf(v)
		for rv.Kind() == reflect.Ptr || rv.Kind() == reflect.Interface {
			if rv.IsNil() {
				break
			}
			rv = rv.Elem()
		}
		if !rv.IsValid() {
			out[k] = NullSafeValue
			continue
		}
		switch rv.Kind() {
		case reflect.Struct, reflect.Slice, reflect.Array, reflect.Map:
			out[k] = DefaultObjectAdapter.NativeToValue(v)
		default:
			out[k] = v
		}
	}
	return out
}

// NewObjectEvaluator creates a new reflection-based Go Object Graph CEL evaluator with bounded LRU caches.
func NewObjectEvaluator(declarations ...cel.EnvOption) *ObjectEvaluator {
	opts := append([]cel.EnvOption{}, celext.GetCustomCELOptions()...)
	opts = append(opts, cel.CustomTypeAdapter(DefaultObjectAdapter), cel.Lib(nullSafeNavigationLib{}))
	opts = append(opts, declarations...)
	baseEnv, _ := cel.NewEnv(opts...)
	return &ObjectEvaluator{
		baseEnvOptions: opts,
		baseEnv:        baseEnv,
		envCache:       NewBoundedLRUCache[string, *cel.Env](maxCachedObjectEnvs),
		prgCache:       NewBoundedLRUCache[string, cel.Program](DefaultMaxASTCacheEntries),
	}
}

const maxCachedObjectEnvs = 256

// DefaultObjectEvaluator is the shared package-level native Go struct/object graph evaluator.
var DefaultObjectEvaluator = NewObjectEvaluator()

// Evaluate evaluates a Google CEL boolean filter against any native Go struct, pointer, slice, or map.
func (e *ObjectEvaluator) Evaluate(filter string, rootVarName string, input any) (bool, error) {
	startTime := time.Now()
	origFilter := strings.TrimSpace(filter)
	if len(origFilter) > MaxExpressionBytes {
		return false, fmt.Errorf("CEL expression length (%d bytes) exceeds maximum allowed (%d bytes)", len(origFilter), MaxExpressionBytes)
	}
	cleanFilter, hadAtAttr, hadHyphen := celext.DesugarSelectorsWithFlags(origFilter)
	if cleanFilter == "" {
		return true, nil
	}
	if input == nil {
		return false, fmt.Errorf("cannot evaluate CEL filter on nil object")
	}

	compileStart := time.Now()
	prg, activation, envHit, prgHit, err := e.compileOrGetCachedProgram(cleanFilter, input, rootVarName, "invalid CEL object filter")
	compileUs := time.Since(compileStart).Microseconds()
	if err != nil {
		totalUs := time.Since(startTime).Microseconds()
		code, hint := celext.ClassifyCELMistake(origFilter, err, hadAtAttr, hadHyphen)
		celext.DefaultTelemetry.Record(celext.EvalDiagnosticEvent{
			Evaluator:            "OBJECT",
			Operation:            "EVALUATE",
			RootVarName:          rootVarName,
			Expression:           origFilter,
			NormalizedExpression: cleanFilter,
			CompileUs:            compileUs,
			DurationUs:           totalUs,
			DurationMs:           totalUs / 1000,
			EnvCacheHit:          envHit,
			ProgramCacheHit:      prgHit,
			DesugaredAtAttr:      hadAtAttr,
			DesugaredHyphen:      hadHyphen,
			Status:               "ERROR",
			MistakeCode:          code,
			ErrorMessage:         err.Error(),
			Hint:                 hint,
		})
		return false, err
	}

	evalStart := time.Now()
	out, _, err := prg.Eval(activation)
	evalUs := time.Since(evalStart).Microseconds()
	totalUs := time.Since(startTime).Microseconds()
	if err != nil {
		evalErr := fmt.Errorf("object evaluation error: %w", err)
		code, hint := celext.ClassifyCELMistake(origFilter, evalErr, hadAtAttr, hadHyphen)
		celext.DefaultTelemetry.Record(celext.EvalDiagnosticEvent{
			Evaluator:            "OBJECT",
			Operation:            "EVALUATE",
			RootVarName:          rootVarName,
			Expression:           origFilter,
			NormalizedExpression: cleanFilter,
			CompileUs:            compileUs,
			EvalUs:               evalUs,
			DurationUs:           totalUs,
			DurationMs:           totalUs / 1000,
			EnvCacheHit:          envHit,
			ProgramCacheHit:      prgHit,
			DesugaredAtAttr:      hadAtAttr,
			DesugaredHyphen:      hadHyphen,
			Status:               "ERROR",
			MistakeCode:          code,
			ErrorMessage:         evalErr.Error(),
			Hint:                 hint,
		})
		return false, evalErr
	}

	code, hint := celext.ClassifyCELMistake(origFilter, nil, hadAtAttr, hadHyphen)
	celext.DefaultTelemetry.Record(celext.EvalDiagnosticEvent{
		Evaluator:            "OBJECT",
		Operation:            "EVALUATE",
		RootVarName:          rootVarName,
		Expression:           origFilter,
		NormalizedExpression: cleanFilter,
		CompileUs:            compileUs,
		EvalUs:               evalUs,
		DurationUs:           totalUs,
		DurationMs:           totalUs / 1000,
		EnvCacheHit:          envHit,
		ProgramCacheHit:      prgHit,
		DesugaredAtAttr:      hadAtAttr,
		DesugaredHyphen:      hadHyphen,
		Status:               "OK",
		MistakeCode:          code,
		Hint:                 hint,
	})

	if b, ok := out.Value().(bool); ok {
		return b, nil
	}
	if refVal, ok := out.(ref.Val); ok {
		if b, ok := refVal.Value().(bool); ok {
			return b, nil
		}
	}
	return false, fmt.Errorf("CEL expression did not return boolean: %v", out)
}

// Query executes an arbitrary Google CEL expression (projections, comprehensions, calculations)
// directly against a native Go struct/slice/map graph and returns the unwrapped result.
func (e *ObjectEvaluator) Query(expression string, rootVarName string, input any) (any, error) {
	origExpr := strings.TrimSpace(expression)
	if len(origExpr) > MaxExpressionBytes {
		return nil, fmt.Errorf("CEL expression length (%d bytes) exceeds maximum allowed (%d bytes)", len(origExpr), MaxExpressionBytes)
	}
	cleanExpr, _, _ := celext.DesugarSelectorsWithFlags(origExpr)
	if cleanExpr == "" {
		return nil, fmt.Errorf("empty CEL query expression")
	}
	if input == nil {
		return nil, fmt.Errorf("cannot query nil object")
	}

	prg, activation, _, _, err := e.compileOrGetCachedProgram(cleanExpr, input, rootVarName, "invalid CEL object query")
	if err != nil {
		return nil, err
	}

	out, _, err := prg.Eval(activation)
	if err != nil {
		return nil, fmt.Errorf("object query evaluation error: %w", err)
	}
	if out == NullSafeValue {
		return nil, nil
	}
	return celunwrap.Unwrap(out), nil
}

// EvaluateObject evaluates a CEL boolean filter against a native Go struct or object graph using DefaultObjectEvaluator.
func EvaluateObject(filter string, rootVarName string, input any) (bool, error) {
	return DefaultObjectEvaluator.Evaluate(filter, rootVarName, input)
}

// EvaluateTypedObject evaluates a CEL boolean filter against a strongly-typed Go struct `T` using its Cold-Load GraphTypeToken[T].
func EvaluateTypedObject[T any](_ GraphTypeToken[T], filter string, rootVarName string, input T) (bool, error) {
	return DefaultObjectEvaluator.Evaluate(filter, rootVarName, input)
}

// QueryObject executes a CEL query expression against a native Go struct or object graph using DefaultObjectEvaluator.
func QueryObject(expression string, rootVarName string, input any) (any, error) {
	return DefaultObjectEvaluator.Query(expression, rootVarName, input)
}

// FilterSlice filters a strongly-typed Go slice `[]T` using a Google CEL predicate without JSON serialization.
func FilterSlice[T any](items []T, itemVarName string, celPredicate string) ([]T, error) {
	return FilterSliceWithMode(items, itemVarName, celPredicate, "MATCH")
}

// FilterSliceWithMode filters a strongly-typed Go slice `[]T` according to mode ("MATCH" or "NON_MATCH").
func FilterSliceWithMode[T any](items []T, itemVarName string, celPredicate string, mode string) ([]T, error) {
	origPred := strings.TrimSpace(celPredicate)
	if len(origPred) > MaxExpressionBytes {
		return nil, fmt.Errorf("CEL predicate length (%d bytes) exceeds maximum allowed (%d bytes)", len(origPred), MaxExpressionBytes)
	}
	cleanPred := celext.DesugarHyphenatedSelectors(origPred)
	if cleanPred == "" || len(items) == 0 {
		out := make([]T, len(items))
		copy(out, items)
		return out, nil
	}
	if itemVarName == "" {
		itemVarName = "item"
	}

	var sample any
	hasNonNil := false
	for _, it := range items {
		rv := reflect.ValueOf(it)
		if rv.IsValid() && !(rv.Kind() == reflect.Pointer && rv.IsNil()) {
			sample = it
			hasNonNil = true
			break
		}
	}
	if !hasNonNil {
		// All elements are nil pointers: extract element struct type so field selectors compile cleanly
		var zeroPtr *T
		elemType := reflect.TypeOf(zeroPtr).Elem()
		for elemType.Kind() == reflect.Pointer {
			elemType = elemType.Elem()
		}
		if elemType.Kind() == reflect.Struct {
			sample = reflect.New(elemType).Elem().Interface()
		} else {
			sample = items[0]
		}
	}

	prg, _, _, _, err := DefaultObjectEvaluator.compileOrGetCachedProgram(cleanPred, sample, itemVarName, "invalid CEL slice predicate")
	if err != nil {
		return nil, err
	}

	result := make([]T, 0, len(items))
	nonMatch := strings.EqualFold(mode, "NON_MATCH")
	reusableAct := &lazyStructActivation{rootVarName: itemVarName}

	for _, item := range items {
		bindActivationInPlace(reusableAct, item, itemVarName)
		out, _, evalErr := prg.Eval(reusableAct)
		var matched bool
		if evalErr != nil {
			if reusableAct.rootVal == NullSafeValue {
				matched = false
			} else {
				return nil, fmt.Errorf("slice predicate evaluation error: %w", evalErr)
			}
		} else {
			var ok bool
			matched, ok = out.Value().(bool)
			if !ok {
				return nil, fmt.Errorf("CEL predicate did not return boolean: %v", out)
			}
		}
		if nonMatch {
			matched = !matched
		}
		if matched {
			result = append(result, item)
		}
	}
	return result, nil
}

func (e *ObjectEvaluator) compileOrGetCachedProgram(expression string, input any, rootVarName string, errPrefix string) (cel.Program, interpreter.Activation, bool, bool, error) {
	activation, envSig, varNamesFn, err := buildLazyActivationAndEnvSig(input, rootVarName)
	if err != nil {
		return nil, nil, false, false, err
	}

	prgKey := envSig + "::" + expression
	if cachedPrg, prgHit := e.prgCache.Get(prgKey); prgHit && cachedPrg != nil {
		return cachedPrg, activation, true, true, nil
	}

	var env *cel.Env
	envHit := false
	if cachedEnv, ok := e.envCache.Get(envSig); ok && cachedEnv != nil {
		env = cachedEnv
		envHit = true
	} else {
		varNames := varNamesFn()
		varOpts := make([]cel.EnvOption, 0, len(varNames))
		for _, k := range varNames {
			varOpts = append(varOpts, cel.Variable(k, cel.DynType))
		}
		if e.baseEnv != nil {
			env, err = e.baseEnv.Extend(varOpts...)
		} else {
			allOpts := append([]cel.EnvOption{}, e.baseEnvOptions...)
			allOpts = append(allOpts, varOpts...)
			env, err = cel.NewEnv(allOpts...)
		}
		if err != nil {
			return nil, nil, false, false, fmt.Errorf("failed to create CEL object environment: %w", err)
		}
		e.envCache.Put(envSig, env)
	}

	ast, issues := env.Compile(expression)
	if issues != nil && issues.Err() != nil {
		return nil, nil, envHit, false, fmt.Errorf("%s %q: %w", errPrefix, expression, issues.Err())
	}

	prg, err := env.Program(ast)
	if err != nil {
		return nil, nil, envHit, false, fmt.Errorf("failed to instantiate CEL object program: %w", err)
	}

	e.prgCache.Put(prgKey, prg)
	return prg, activation, envHit, false, nil
}

func buildLazyActivationAndEnvSig(input any, rootVarName string) (interpreter.Activation, string, func() []string, error) {
	rootVal := DefaultObjectAdapter.NativeToValue(input)
	if types.IsError(rootVal) {
		return nil, "", nil, fmt.Errorf("%s", rootVal.(*types.Err).String())
	}

	if sm, ok := rootVal.(*reflectedStructMap); ok && sm.meta != nil {
		// O(1) pre-sorted signature directly from structTypeMetadata; varNames slice allocated ONLY on cold envCache miss!
		envSig := "OBJ_STRUCT|" + rootVarName + "|" + sm.meta.typeSignature
		meta := sm.meta
		varNamesFn := func() []string {
			varNames := make([]string, 0, len(meta.sortedAliasKeys)+3)
			varNames = append(varNames, "payload", "doc")
			if rootVarName != "" && rootVarName != "payload" && rootVarName != "doc" {
				varNames = append(varNames, rootVarName)
			}
			for _, k := range meta.sortedAliasKeys {
				if k != rootVarName && k != "payload" && k != "doc" {
					varNames = append(varNames, k)
				}
			}
			return varNames
		}
		return &lazyStructActivation{
			rootVarName: rootVarName,
			rootVal:     rootVal,
			structMap:   sm,
		}, envSig, varNamesFn, nil
	}

	// Fallback for maps/slices
	vars := make(map[string]any)
	vars["payload"] = rootVal
	vars["doc"] = rootVal
	if rootVarName != "" {
		vars[rootVarName] = rootVal
	}
	if mm, ok := rootVal.(traits.Mapper); ok {
		it := mm.Iterator()
		for it.HasNext() == types.True {
			k := it.Next()
			if ks, isStr := k.(types.String); isStr {
				keyStr := string(ks)
				if _, exists := vars[keyStr]; !exists {
					vars[keyStr] = mm.Get(k)
				}
			}
		}
	}
	varKeys := make([]string, 0, len(vars))
	for k := range vars {
		varKeys = append(varKeys, k)
	}
	sort.Strings(varKeys)
	envSig := "OBJ_DYN|" + rootVarName + "|" + strings.Join(varKeys, ",")
	return &lazyStructActivation{
		rootVarName: rootVarName,
		rootVal:     rootVal,
		fallbackMap: vars,
	}, envSig, func() []string { return varKeys }, nil
}

func bindActivationInPlace(act *lazyStructActivation, input any, rootVarName string) {
	rootVal := DefaultObjectAdapter.NativeToValue(input)
	act.rootVarName = rootVarName
	act.rootVal = rootVal
	if sm, ok := rootVal.(*reflectedStructMap); ok && sm.meta != nil {
		act.structMap = sm
		act.fallbackMap = nil
		return
	}
	act.structMap = nil
	vars := make(map[string]any, 4)
	vars["payload"] = rootVal
	vars["doc"] = rootVal
	if rootVarName != "" {
		vars[rootVarName] = rootVal
	}
	if mm, ok := rootVal.(traits.Mapper); ok {
		it := mm.Iterator()
		for it.HasNext() == types.True {
			k := it.Next()
			if ks, isStr := k.(types.String); isStr {
				keyStr := string(ks)
				if _, exists := vars[keyStr]; !exists {
					vars[keyStr] = mm.Get(k)
				}
			}
		}
	}
	act.fallbackMap = vars
}

func buildObjectActivation(input any, rootVarName string) interpreter.Activation {
	act := &lazyStructActivation{}
	bindActivationInPlace(act, input, rootVarName)
	return act
}
