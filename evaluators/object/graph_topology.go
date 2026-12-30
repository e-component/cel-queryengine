package objecteval

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"

	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
	"github.com/e-component/cel-queryengine/celext"
)

// GraphTypeToken is a compile-time proof token returned by RegisterGraphType[T]()
// proving that the root type T and its reachable DAG were cold-registered at startup.
type GraphTypeToken[T any] struct {
	rootType reflect.Type
	meta     *structTypeMetadata
}

// structTypeMetadata caches reflected field lookup paths, sorted alias keys, and pre-linked
// multi-hop topology paths for a Go struct type.
type structTypeMetadata struct {
	structType        reflect.Type
	typeSignature     string
	fieldIndexByAlias map[string][]int
	canonicalNames    []string
	sortedAliasKeys   []string
	coldRegistered    bool
}

var (
	// coldTypeRegistry holds immutable structTypeMetadata registered at startup via RegisterGraphType[T]().
	coldTypeRegistry sync.Map // map[reflect.Type]*structTypeMetadata
	// hotTypeCache is a bounded LRU cache for dynamically encountered struct types in Hot-Load mode.
	hotTypeCache = NewBoundedLRUCache[reflect.Type, *structTypeMetadata](DefaultMaxHotLoadedTypes)
	// runtimeStrictColdLoadOverride allows tests to verify strict cold-load enforcement dynamically.
	runtimeStrictColdLoadOverride bool
	strictOverrideMu              sync.RWMutex
)

// SetStrictColdLoadOnlyForTesting toggles runtime strict cold-load enforcement (in addition to the `-tags cel_strict_cold_load` compile-time constant).
func SetStrictColdLoadOnlyForTesting(strict bool) {
	strictOverrideMu.Lock()
	runtimeStrictColdLoadOverride = strict
	strictOverrideMu.Unlock()
}

func isStrictColdLoadActive() bool {
	if StrictColdLoadOnly {
		return true
	}
	strictOverrideMu.RLock()
	defer strictOverrideMu.RUnlock()
	return runtimeStrictColdLoadOverride
}

// RegisterGraphType performs a Cold-Load recursive traversal of `T` and all reachable struct types in its DAG
// (cycle-safe) at startup, caching all field access paths and returning a compile-time GraphTypeToken[T].
func RegisterGraphType[T any]() GraphTypeToken[T] {
	var zero T
	rt := reflect.TypeOf(zero)
	if rt == nil {
		// Interface type fallback: obtain reflect.Type from pointer element
		rt = reflect.TypeOf((*T)(nil)).Elem()
	}
	meta := registerTypeDAG(rt, make(map[reflect.Type]bool))
	return GraphTypeToken[T]{
		rootType: rt,
		meta:     meta,
	}
}

// RegisterGraphTypes performs a Cold-Load recursive DAG registration for one or more sample struct instances or pointers.
func RegisterGraphTypes(samples ...any) {
	visited := make(map[reflect.Type]bool)
	for _, s := range samples {
		if s == nil {
			continue
		}
		registerTypeDAG(reflect.TypeOf(s), visited)
	}
}

func registerTypeDAG(t reflect.Type, visited map[reflect.Type]bool) *structTypeMetadata {
	if t == nil {
		return nil
	}
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		t = t.Elem()
	}
	if t.Kind() == reflect.Map {
		registerTypeDAG(t.Key(), visited)
		return registerTypeDAG(t.Elem(), visited)
	}
	if t.Kind() != reflect.Struct || t == timeType {
		return nil
	}
	if visited[t] {
		if existing, ok := coldTypeRegistry.Load(t); ok {
			return existing.(*structTypeMetadata)
		}
		return nil
	}
	visited[t] = true

	meta := buildStructMetadata(t, true)
	coldTypeRegistry.Store(t, meta)

	// Recursively walk all exported fields to pre-register the entire reachable DAG
	numField := t.NumField()
	for i := 0; i < numField; i++ {
		sf := t.Field(i)
		if !sf.IsExported() {
			continue
		}
		registerTypeDAG(sf.Type, visited)
	}
	return meta
}

func getStructMetadata(t reflect.Type) (*structTypeMetadata, error) {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return nil, nil
	}

	// 1. Check Cold-Load Registry first (O(1) lock-free sync.Map)
	if cached, ok := coldTypeRegistry.Load(t); ok {
		return cached.(*structTypeMetadata), nil
	}

	// 2. If StrictColdLoadOnly is enabled (via `-tags cel_strict_cold_load` or test override), fail fast!
	if isStrictColdLoadActive() {
		return nil, fmt.Errorf("StrictColdLoadOnly violation: struct type %q (%s) was not cold-registered via RegisterGraphType[T]() at startup", t.Name(), t.PkgPath())
	}

	// 3. Hot-Load bounded LRU lookup / single-pass build
	if cached, ok := hotTypeCache.Get(t); ok {
		return cached, nil
	}

	meta := buildStructMetadata(t, false)
	hotTypeCache.Put(t, meta)
	return meta, nil
}

func buildStructMetadata(t reflect.Type, cold bool) *structTypeMetadata {
	meta := &structTypeMetadata{
		structType:        t,
		fieldIndexByAlias: make(map[string][]int),
		coldRegistered:    cold,
	}
	populateStructFields(t, nil, meta)

	aliasKeys := make([]string, 0, len(meta.fieldIndexByAlias))
	for k := range meta.fieldIndexByAlias {
		aliasKeys = append(aliasKeys, k)
	}
	sort.Strings(aliasKeys)
	meta.sortedAliasKeys = aliasKeys
	meta.typeSignature = t.PkgPath() + "." + t.Name() + "|" + strings.Join(aliasKeys, ",")
	return meta
}

// nullSafeSingleton is a singleton CEL Mapper/Null value that returns NullValue for any chained `.field` access
// when an intermediate struct pointer in a path (`order.customer.address.city` where `customer == nil`) is nil.
type nullSafeObjectValue struct{}

var NullSafeValue ref.Val = &nullSafeObjectValue{}

func (n *nullSafeObjectValue) ConvertToNative(typeDesc reflect.Type) (any, error) {
	return types.NullValue.ConvertToNative(typeDesc)
}
func (n *nullSafeObjectValue) ConvertToType(typeVal ref.Type) ref.Val {
	return types.NullValue.ConvertToType(typeVal)
}
func (n *nullSafeObjectValue) Equal(other ref.Val) ref.Val {
	if other == nil || other == types.NullValue || other == NullSafeValue {
		return types.True
	}
	return types.False
}
func (n *nullSafeObjectValue) Type() ref.Type { return types.NullType }
func (n *nullSafeObjectValue) Value() any     { return types.NullValue.Value() }
func (n *nullSafeObjectValue) Find(key ref.Val) (ref.Val, bool) {
	return NullSafeValue, true
}
func (n *nullSafeObjectValue) Get(key ref.Val) ref.Val {
	return NullSafeValue
}
func (n *nullSafeObjectValue) Contains(key ref.Val) ref.Val {
	return types.False
}
func (n *nullSafeObjectValue) Size() ref.Val {
	return types.Int(0)
}
func (n *nullSafeObjectValue) Iterator() traits.Iterator {
	return &structFieldIterator{}
}

// cloneValueSpine creates a shallow copy of a struct or pointer-to-struct so Copy-on-Write mutations
// never modify the caller's original object graph.
func cloneValueSpine(v reflect.Value) reflect.Value {
	if !v.IsValid() {
		return v
	}
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return v
		}
		elem := v.Elem()
		newPtr := reflect.New(elem.Type())
		newPtr.Elem().Set(elem)
		return newPtr
	}
	if v.Kind() == reflect.Struct {
		newPtr := reflect.New(v.Type())
		newPtr.Elem().Set(v)
		return newPtr.Elem()
	}
	return v
}

// FilterGraphObject prunes a nested slice deep inside a native Go struct/pointer graph along `collectionPath`
// (e.g. "Customer.Orders" or "items") using Copy-on-Write spine cloning and returns a new `T` without mutating `root`.
func FilterGraphObject[T any](root T, collectionPath string, itemVarName string, celPredicate string, mode ...string) (T, error) {
	var zero T
	rv := reflect.ValueOf(root)
	if !rv.IsValid() || (rv.Kind() == reflect.Pointer && rv.IsNil()) {
		return root, nil
	}

	resolvedMode := "MATCH"
	if len(mode) > 0 && strings.TrimSpace(mode[0]) != "" {
		resolvedMode = mode[0]
	}

	cleanPath := strings.TrimSpace(collectionPath)
	if cleanPath == "" || cleanPath == "." {
		return zero, fmt.Errorf("collectionPath cannot be empty for FilterGraphObject; use FilterSlice for top-level slices")
	}

	parts := strings.Split(cleanPath, ".")
	// If the first path segment matches the root struct name or camelCase alias (e.g. "order.items"), strip it
	rootMeta, err := getStructMetadata(rv.Type())
	if err != nil {
		return zero, err
	}
	if rootMeta != nil && len(parts) > 1 {
		if _, isField := rootMeta.fieldIndexByAlias[parts[0]]; !isField {
			parts = parts[1:]
		}
	}

	clonedRoot, err := cowFilterPath(rv, parts, itemVarName, celPredicate, resolvedMode)
	if err != nil {
		return zero, err
	}
	return clonedRoot.Interface().(T), nil
}

func cowFilterPath(curr reflect.Value, parts []string, itemVarName string, celPredicate string, mode string) (reflect.Value, error) {
	isPtr := curr.Kind() == reflect.Pointer
	if isPtr && curr.IsNil() {
		return curr, nil
	}

	cloned := cloneValueSpine(curr)
	structVal := cloned
	if isPtr {
		structVal = cloned.Elem()
	}
	if structVal.Kind() != reflect.Struct {
		return curr, fmt.Errorf("expected struct at %q, got %s", strings.Join(parts, "."), structVal.Kind())
	}

	meta, err := getStructMetadata(structVal.Type())
	if err != nil {
		return curr, err
	}
	seg := parts[0]
	idxPath, found := meta.fieldIndexByAlias[seg]
	if !found {
		for alias, p := range meta.fieldIndexByAlias {
			if strings.EqualFold(alias, seg) {
				idxPath = p
				found = true
				break
			}
		}
	}
	if !found {
		return curr, fmt.Errorf("field %q not found on struct %s", seg, structVal.Type().Name())
	}

	// Navigate embedded struct chain if len(idxPath) > 1, cloning along embedded pointers
	fieldVal := resolveAddressableFieldWithCOW(structVal, idxPath)

	if len(parts) == 1 {
		// Target collection reached!
		targetSlice := fieldVal
		wasSlicePtr := targetSlice.Kind() == reflect.Pointer
		if wasSlicePtr {
			if targetSlice.IsNil() {
				return cloned, nil
			}
			targetSlice = targetSlice.Elem()
		}
		if targetSlice.Kind() != reflect.Slice {
			return curr, fmt.Errorf("target field %q on %s is not a slice (got %s)", seg, structVal.Type().Name(), targetSlice.Kind())
		}

		filteredSlice, err := filterReflectSlice(targetSlice, itemVarName, celPredicate, mode)
		if err != nil {
			return curr, err
		}
		if wasSlicePtr {
			newSlicePtr := reflect.New(targetSlice.Type())
			newSlicePtr.Elem().Set(filteredSlice)
			fieldVal.Set(newSlicePtr)
		} else {
			fieldVal.Set(filteredSlice)
		}
		return cloned, nil
	}

	// Intermediate struct or slice of structs along the path
	if fieldVal.Kind() == reflect.Slice {
		n := fieldVal.Len()
		newSlice := reflect.MakeSlice(fieldVal.Type(), n, n)
		for i := 0; i < n; i++ {
			updatedElem, err := cowFilterPath(fieldVal.Index(i), parts[1:], itemVarName, celPredicate, mode)
			if err != nil {
				return curr, err
			}
			newSlice.Index(i).Set(updatedElem)
		}
		fieldVal.Set(newSlice)
		return cloned, nil
	}

	updatedChild, err := cowFilterPath(fieldVal, parts[1:], itemVarName, celPredicate, mode)
	if err != nil {
		return curr, err
	}
	fieldVal.Set(updatedChild)
	return cloned, nil
}

func resolveAddressableFieldWithCOW(structVal reflect.Value, idxPath []int) reflect.Value {
	curr := structVal
	for i := 0; i < len(idxPath)-1; i++ {
		f := curr.Field(idxPath[i])
		if f.Kind() == reflect.Pointer {
			if f.IsNil() {
				f.Set(reflect.New(f.Type().Elem()))
			} else {
				f.Set(cloneValueSpine(f))
			}
			curr = f.Elem()
		} else {
			curr = f
		}
	}
	return curr.Field(idxPath[len(idxPath)-1])
}

func filterReflectSlice(sliceVal reflect.Value, itemVarName string, celPredicate string, mode string) (reflect.Value, error) {
	n := sliceVal.Len()
	cleanPred := celext.DesugarHyphenatedSelectors(strings.TrimSpace(celPredicate))
	if cleanPred == "" || n == 0 {
		copied := reflect.MakeSlice(sliceVal.Type(), n, n)
		reflect.Copy(copied, sliceVal)
		return copied, nil
	}
	if itemVarName == "" {
		itemVarName = "item"
	}

	var firstItem any
	foundNonNil := false
	for i := 0; i < n; i++ {
		elem := sliceVal.Index(i)
		if !(elem.Kind() == reflect.Pointer && elem.IsNil()) {
			firstItem = elem.Interface()
			foundNonNil = true
			break
		}
	}
	if !foundNonNil {
		elemType := sliceVal.Type().Elem()
		for elemType.Kind() == reflect.Pointer {
			elemType = elemType.Elem()
		}
		if elemType.Kind() == reflect.Struct {
			firstItem = reflect.New(elemType).Elem().Interface()
		} else {
			firstItem = sliceVal.Index(0).Interface()
		}
	}

	prg, _, _, _, err := DefaultObjectEvaluator.compileOrGetCachedProgram(cleanPred, firstItem, itemVarName, "invalid CEL slice predicate")
	if err != nil {
		return reflect.Value{}, err
	}

	nonMatch := strings.EqualFold(mode, "NON_MATCH")
	result := reflect.MakeSlice(sliceVal.Type(), 0, n)
	reusableAct := &lazyStructActivation{rootVarName: itemVarName}

	for i := 0; i < n; i++ {
		elemVal := sliceVal.Index(i)
		bindActivationInPlace(reusableAct, elemVal.Interface(), itemVarName)
		out, _, evalErr := prg.Eval(reusableAct)
		var matched bool
		if evalErr != nil {
			if reusableAct.rootVal == NullSafeValue {
				matched = false
			} else {
				return reflect.Value{}, fmt.Errorf("slice predicate evaluation error: %w", evalErr)
			}
		} else {
			var ok bool
			matched, ok = out.Value().(bool)
			if !ok {
				return reflect.Value{}, fmt.Errorf("CEL predicate did not return boolean: %v", out)
			}
		}
		if nonMatch {
			matched = !matched
		}
		if matched {
			result = reflect.Append(result, elemVal)
		}
	}
	return result, nil
}

// ApplyObjectFieldMask applies an AIP-157 FieldMask (`maskPaths`, e.g. `[]string{"orderId", "customer.name", "items.sku"}`)
// to a native Go struct/pointer graph using Copy-on-Write semantics, returning a new `T` where only masked fields are retained
// and all unmasked fields are zeroed—leaving the caller's original `source` 100% untouched.
func ApplyObjectFieldMask[T any](source T, maskPaths []string) (T, error) {
	var zero T
	if len(maskPaths) == 0 {
		return source, nil
	}
	rv := reflect.ValueOf(source)
	if !rv.IsValid() || (rv.Kind() == reflect.Pointer && rv.IsNil()) {
		return source, nil
	}

	// Build hierarchical mask tree: topSegment -> child sub-paths
	maskTree := make(map[string][]string)
	for _, rawPath := range maskPaths {
		p := strings.TrimSpace(rawPath)
		if p == "" || p == "*" {
			return source, nil
		}
		parts := strings.SplitN(p, ".", 2)
		head := parts[0]
		if _, exists := maskTree[head]; !exists {
			maskTree[head] = nil
		}
		if len(parts) == 2 && parts[1] != "" {
			maskTree[head] = append(maskTree[head], parts[1])
		}
	}

	maskedVal, err := cowApplyMask(rv, maskTree)
	if err != nil {
		return zero, err
	}
	return maskedVal.Interface().(T), nil
}

func cowApplyMask(curr reflect.Value, maskTree map[string][]string) (reflect.Value, error) {
	if !curr.IsValid() {
		return curr, nil
	}
	isPtr := curr.Kind() == reflect.Pointer
	if isPtr {
		if curr.IsNil() {
			return curr, nil
		}
		curr = curr.Elem()
	}

	if curr.Kind() == reflect.Slice {
		n := curr.Len()
		newSlice := reflect.MakeSlice(curr.Type(), n, n)
		for i := 0; i < n; i++ {
			maskedElem, err := cowApplyMask(curr.Index(i), maskTree)
			if err != nil {
				return curr, err
			}
			newSlice.Index(i).Set(maskedElem)
		}
		if isPtr {
			ptr := reflect.New(newSlice.Type())
			ptr.Elem().Set(newSlice)
			return ptr, nil
		}
		return newSlice, nil
	}

	if curr.Kind() != reflect.Struct || curr.Type() == timeType {
		if isPtr {
			ptr := reflect.New(curr.Type())
			ptr.Elem().Set(curr)
			return ptr, nil
		}
		return curr, nil
	}

	meta, err := getStructMetadata(curr.Type())
	if err != nil {
		return curr, err
	}

	// Allocate a brand-new zeroed struct of the same type (Copy-on-Write) and copy ONLY masked fields!
	newStructPtr := reflect.New(curr.Type())
	newStruct := newStructPtr.Elem()

	for headKey, subPaths := range maskTree {
		idxPath, found := meta.fieldIndexByAlias[headKey]
		if !found {
			for alias, p := range meta.fieldIndexByAlias {
				if strings.EqualFold(alias, headKey) {
					idxPath = p
					found = true
					break
				}
			}
		}
		if !found {
			continue
		}

		srcField := curr.FieldByIndex(idxPath)
		dstField := resolveAddressableFieldWithCOW(newStruct, idxPath)

		if len(subPaths) == 0 {
			// Leaf mask: copy entire field value
			dstField.Set(srcField)
		} else {
			// Nested mask: recursively mask child struct or slice of structs
			subTree := make(map[string][]string)
			for _, sp := range subPaths {
				parts := strings.SplitN(sp, ".", 2)
				if _, exists := subTree[parts[0]]; !exists {
					subTree[parts[0]] = nil
				}
				if len(parts) == 2 && parts[1] != "" {
					subTree[parts[0]] = append(subTree[parts[0]], parts[1])
				}
			}
			maskedChild, err := cowApplyMask(srcField, subTree)
			if err != nil {
				return curr, err
			}
			dstField.Set(maskedChild)
		}
	}

	if isPtr {
		return newStructPtr, nil
	}
	return newStruct, nil
}
