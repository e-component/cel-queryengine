//go:build cel_strict_cold_load

package objecteval

// StrictColdLoadOnly is a compile-time constant controlled by `-tags cel_strict_cold_load`.
// When true, only types explicitly registered at startup via RegisterGraphType[T]() / RegisterGraphTypes(...) are permitted.
const StrictColdLoadOnly = true
