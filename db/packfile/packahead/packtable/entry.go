package packtable

// Key identifies a value: the last 16 bytes of its digest.
type Key [16]byte

// Entry is a key and the location of its value.
type Entry struct {
	// Key identifies the value.
	Key Key
	// Location is where a pack holds it.
	Location Location
}
