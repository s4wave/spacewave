package space_backup_restore

// SpaceInventory lists the restorable objects discovered in a mounted backup.
type SpaceInventory struct {
	// UnixFSKeys are the sorted World keys of all UnixFS objects.
	UnixFSKeys []string
	// GitRepoKeys are the sorted World keys of all git/repo objects.
	GitRepoKeys []string
	// SecretKeys are the sorted World keys of all spacewave/secret objects.
	SecretKeys []string
	// TypeCounts maps each present World type ID to its object count.
	TypeCounts map[string]uint64
}
