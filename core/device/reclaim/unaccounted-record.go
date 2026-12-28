package device_reclaim

// UnaccountedRecord is a saved record whose process group is unknown. Its
// processes may still run.
type UnaccountedRecord struct {
	// Name is the file name of the record.
	Name string
	// Reason says why the record proves nothing.
	Reason string
}
