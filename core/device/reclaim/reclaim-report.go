package device_reclaim

// ReclaimReport summarizes one pass over tracked Spacewave process groups. It
// covers only recorded groups, so an empty report does not show that the
// computer is free.
type ReclaimReport struct {
	// Stopped holds verified process groups that exited.
	Stopped []ProcessRecord
	// DroppedStale holds records whose boot ID or start time no longer matched.
	DroppedStale []ProcessRecord
	// OrphanedGroups holds groups whose leader exited while members remained.
	OrphanedGroups []ProcessRecord
	// StillRunning holds verified groups that run and whose daemon is gone.
	StillRunning []ProcessRecord
	// DaemonOwned holds groups whose daemon still runs. That daemon stops its
	// controllers before its processes, so that no job is marked failed.
	DaemonOwned []ProcessRecord
	// Unaccounted holds records that could not be read or checked.
	Unaccounted []UnaccountedRecord
}
