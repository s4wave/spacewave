package packtable

// MaxPacks bounds a Location's Pack.
const MaxPacks = 1 << 26

// MaxPackBytes bounds a Location's Offset and Size.
const MaxPackBytes = 1 << 26

// Location is where a pack holds a value.
type Location struct {
	// Pack is the pack's number, below MaxPacks.
	Pack uint32
	// Offset is the value's offset in the pack, below MaxPackBytes.
	Offset uint32
	// Size is the value's length, below MaxPackBytes.
	Size uint32
	// Read is a mark the caller keeps with the value.
	Read bool
}

// End returns the offset just past the value.
func (l Location) End() int64 {
	return int64(l.Offset) + int64(l.Size)
}
