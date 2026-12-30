package objecteval

import (
	"reflect"

	"github.com/e-component/cel-queryengine/celext"
)

const (
	// DefaultMaxASTCacheEntries bounds the compiled CEL Program/AST LRU cache to prevent memory bloat from dynamic expressions.
	DefaultMaxASTCacheEntries = celext.DefaultMaxASTCacheEntries
	// DefaultMaxHotLoadedTypes bounds the number of dynamically reflected types in Hot-Load mode.
	DefaultMaxHotLoadedTypes = 2048
	// MaxExpressionBytes protects the parser/compiler against adversarial mega-expressions.
	MaxExpressionBytes = celext.MaxExpressionBytes
)

// BoundedLRUCache is a thread-safe, 16-way sharded O(1) bounded LRU cache backed by celext.ShardedLRUCache.
type BoundedLRUCache[K comparable, V any] struct {
	inner *celext.ShardedLRUCache[K, V]
}

// NewBoundedLRUCache creates a new thread-safe sharded BoundedLRUCache with the specified maximum capacity.
func NewBoundedLRUCache[K comparable, V any](capacity int) *BoundedLRUCache[K, V] {
	var zero K
	if _, isReflectType := any(zero).(reflect.Type); isReflectType {
		return &BoundedLRUCache[K, V]{
			inner: celext.NewShardedLRUCache[K, V](capacity, func(k K) uint64 {
				if rt, ok := any(k).(reflect.Type); ok && rt != nil {
					return celext.HashStringFNV1a(rt.PkgPath() + "." + rt.String())
				}
				return 0
			}),
		}
	}
	return &BoundedLRUCache[K, V]{
		inner: celext.NewShardedLRUCache[K, V](capacity),
	}
}

// Get retrieves a value from the sharded LRU cache.
func (c *BoundedLRUCache[K, V]) Get(key K) (V, bool) {
	return c.inner.Get(key)
}

// Put inserts or updates a key-value pair in the sharded LRU cache.
func (c *BoundedLRUCache[K, V]) Put(key K, value V) {
	c.inner.Put(key, value)
}

// Len returns the current number of entries across all shards.
func (c *BoundedLRUCache[K, V]) Len() int {
	return c.inner.Len()
}
