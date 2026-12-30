//go:build !cel_strict_cold_load

package objecteval

// StrictColdLoadOnly is a compile-time constant controlled by `-tags cel_strict_cold_load`.
// When false (default), unknown struct types are automatically Hot-Loaded into the bounded structural cache on first sight.
const StrictColdLoadOnly = false
