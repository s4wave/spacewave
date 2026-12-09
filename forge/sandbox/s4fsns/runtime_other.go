//go:build tinygo || js || wasip1

// Package sandbox_s4fsns is unavailable on browser and WASI targets because
// Linux s4fs namespaces require native host OS support.
package sandbox_s4fsns
