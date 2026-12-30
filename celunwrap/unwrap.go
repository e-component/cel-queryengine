package celunwrap

import (
	"fmt"
	"time"

	"cel.dev/cel-go/common/types"
	"cel.dev/cel-go/common/types/ref"
	"cel.dev/cel-go/common/types/traits"
)

// Unwrap converts a CEL ref.Val into native Go types (primitives, []any, map[string]any).
func Unwrap(val ref.Val) any {
	if val == nil {
		return nil
	}
	if types.IsError(val) || types.IsUnknown(val) {
		return val
	}

	// 1. Lister trait (CEL lists)
	if lister, ok := val.(traits.Lister); ok {
		sz := lister.Size()
		if szVal, ok := sz.Value().(int64); ok {
			result := make([]any, szVal)
			for i := int64(0); i < szVal; i++ {
				elem := lister.Get(types.Int(i))
				result[i] = Unwrap(elem)
			}
			return result
		}
	}

	// 2. Mapper trait (CEL maps)
	if mapper, ok := val.(traits.Mapper); ok {
		result := make(map[string]any)
		it := mapper.Iterator()
		for it.HasNext() == types.True {
			k := it.Next()
			v := mapper.Get(k)
			keyStr := fmt.Sprintf("%v", Unwrap(k))
			result[keyStr] = Unwrap(v)
		}
		// If this is an XML leaf node containing text and attributes (value or #text), unwrap to scalar
		if textVal, hasVal := result["value"]; hasVal {
			isLeaf := true
			for k, v := range result {
				if k == "value" || k == "#text" || (len(k) > 0 && k[0] == '@') {
					continue
				}
				if _, isMap := v.(map[string]any); isMap {
					isLeaf = false
					break
				}
				if _, isList := v.([]any); isList {
					isLeaf = false
					break
				}
			}
			if isLeaf {
				return textVal
			}
		}
		return result
	}


	// 3. Raw value
	raw := val.Value()
	if refV, ok := raw.(ref.Val); ok {
		return Unwrap(refV)
	}
	if t, ok := raw.(time.Time); ok {
		return t.Format(time.RFC3339)
	}

	return raw
}
