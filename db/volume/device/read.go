package device

// Read is one positional read.
type Read struct {
	// Name is the file to read.
	Name string
	// Offset is the byte offset of the first byte to read.
	Offset int64
	// Data receives len(Data) bytes.
	Data []byte
}
