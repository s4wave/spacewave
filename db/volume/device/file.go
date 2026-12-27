package device

// File describes one file on a device.
type File struct {
	// Name is the file name.
	Name string
	// Size is the file length in bytes.
	Size int64
}
