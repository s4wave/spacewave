package dst

// FaultStats counts storage mutations and injected faults on a FaultDevice.
type FaultStats struct {
	// Writes counts total device Write calls.
	Writes int
	// Flushes counts Write calls issued with flush=true.
	Flushes int
	// Truncates counts total device Truncate calls.
	Truncates int
	// NoSpaceInjected counts injected ErrNoSpace failures.
	NoSpaceInjected int
	// FsyncDropsInjected counts injected ErrFsyncDropped failures.
	FsyncDropsInjected int
	// CrashesInjected counts device.ErrCrashed failures.
	CrashesInjected int
	// PowerLosses counts simulated PowerLoss recoveries.
	PowerLosses int
	// TornPrefixesWritten counts partial unflushed writes left before faults.
	TornPrefixesWritten int
}
