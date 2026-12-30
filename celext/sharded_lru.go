package celext

import (
	"container/list"
	"fmt"
	"sync"
)

const (
	numLRUShards = 16
	lruShardMask = numLRUShards - 1

	// DefaultMaxASTCacheEntries bounds compiled CEL Program/AST LRU caches.
	DefaultMaxASTCacheEntries = 1024
	// MaxExpressionBytes protects the parser/compiler against adversarial mega-expressions.
	MaxExpressionBytes = 8192
)

type shardedLRUEntry[K comparable, V any] struct {
	key   K
	value V
}

type lruShard[K comparable, V any] struct {
	mu       sync.RWMutex
	capacity int
	items    map[K]*list.Element
	evict    *list.List
}

// ShardedLRUCache is a high-concurrency, 16-way sharded bounded LRU cache.
// Small caches (< 64 entries) automatically use a single shard for exact LRU eviction order,
// while production caches (>= 64 entries) partition across 16 shards with RLock MRU fast-path.
type ShardedLRUCache[K comparable, V any] struct {
	shards    [numLRUShards]lruShard[K, V]
	shardMask uint64
	hashFn    func(K) uint64
}

// NewShardedLRUCache creates a bounded LRU cache with an optional custom hash function.
// If hashFn is nil, string keys use inline FNV-1a and other comparable keys use a default hash.
func NewShardedLRUCache[K comparable, V any](capacity int, hashFn ...func(K) uint64) *ShardedLRUCache[K, V] {
	if capacity <= 0 {
		capacity = DefaultMaxASTCacheEntries
	}

	activeShards := numLRUShards
	mask := uint64(lruShardMask)
	perShard := capacity / numLRUShards
	if capacity < numLRUShards*4 {
		activeShards = 1
		mask = 0
		perShard = capacity
	}

	var fn func(K) uint64
	if len(hashFn) > 0 && hashFn[0] != nil {
		fn = hashFn[0]
	} else {
		fn = defaultComparableHash[K]
	}

	c := &ShardedLRUCache[K, V]{
		shardMask: mask,
		hashFn:    fn,
	}
	for i := 0; i < activeShards; i++ {
		capThis := perShard
		if activeShards > 1 && i < (capacity%numLRUShards) {
			capThis++
		}
		c.shards[i] = lruShard[K, V]{
			capacity: capThis,
			items:    make(map[K]*list.Element, capThis),
			evict:    list.New(),
		}
	}
	return c
}

// NewStringLRUCache creates a zero-allocation FNV-1a sharded LRU cache specialized for string keys.
func NewStringLRUCache[V any](capacity int) *ShardedLRUCache[string, V] {
	return NewShardedLRUCache[string, V](capacity, HashStringFNV1a)
}

// HashStringFNV1a computes an inline 64-bit FNV-1a hash of s with zero heap allocations.
func HashStringFNV1a(s string) uint64 {
	const offset64 = 14695981039346656037
	const prime64 = 1099511628211
	var h uint64 = offset64
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= prime64
	}
	return h
}

func defaultComparableHash[K comparable](key K) uint64 {
	if s, ok := any(key).(string); ok {
		return HashStringFNV1a(s)
	}
	if s, ok := any(key).(fmt.Stringer); ok {
		return HashStringFNV1a(s.String())
	}
	return HashStringFNV1a(fmt.Sprintf("%v", key))
}

func (c *ShardedLRUCache[K, V]) shardFor(key K) *lruShard[K, V] {
	if c.shardMask == 0 {
		return &c.shards[0]
	}
	return &c.shards[c.hashFn(key)&c.shardMask]
}

// Get retrieves a value from the cache. When the entry is already at the front of its shard's
// recency list, Get completes under RLock without taking an exclusive write lock.
func (c *ShardedLRUCache[K, V]) Get(key K) (V, bool) {
	s := c.shardFor(key)

	s.mu.RLock()
	elem, ok := s.items[key]
	if !ok {
		s.mu.RUnlock()
		var zero V
		return zero, false
	}
	if elem == s.evict.Front() {
		val := elem.Value.(*shardedLRUEntry[K, V]).value
		s.mu.RUnlock()
		return val, true
	}
	s.mu.RUnlock()

	s.mu.Lock()
	if elem, ok = s.items[key]; ok {
		s.evict.MoveToFront(elem)
		val := elem.Value.(*shardedLRUEntry[K, V]).value
		s.mu.Unlock()
		return val, true
	}
	s.mu.Unlock()

	var zero V
	return zero, false
}

// Put inserts or updates a key-value pair in its target shard, evicting only the shard's
// least-recently-used entry when full.
func (c *ShardedLRUCache[K, V]) Put(key K, value V) {
	s := c.shardFor(key)
	s.mu.Lock()
	defer s.mu.Unlock()

	if elem, ok := s.items[key]; ok {
		s.evict.MoveToFront(elem)
		elem.Value.(*shardedLRUEntry[K, V]).value = value
		return
	}

	if s.evict.Len() >= s.capacity {
		if oldest := s.evict.Back(); oldest != nil {
			s.evict.Remove(oldest)
			oldEntry := oldest.Value.(*shardedLRUEntry[K, V])
			delete(s.items, oldEntry.key)
		}
	}

	elem := s.evict.PushFront(&shardedLRUEntry[K, V]{
		key:   key,
		value: value,
	})
	s.items[key] = elem
}

// Len returns the total number of entries across all shards.
func (c *ShardedLRUCache[K, V]) Len() int {
	total := 0
	limit := int(c.shardMask) + 1
	for i := 0; i < limit; i++ {
		s := &c.shards[i]
		s.mu.RLock()
		total += s.evict.Len()
		s.mu.RUnlock()
	}
	return total
}
