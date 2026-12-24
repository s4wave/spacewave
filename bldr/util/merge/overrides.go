package merge

// ApplyOverrides merges the override stored under each key into conf.
//
// It applies the keys in order, so the value from a later key wins. Keys with
// no override are skipped.
func ApplyOverrides[C interface{ Merge(C) }](conf C, overrides map[string]C, keys ...string) {
	for _, key := range keys {
		if override, ok := overrides[key]; ok {
			conf.Merge(override)
		}
	}
}
