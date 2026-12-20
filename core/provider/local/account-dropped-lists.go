package provider_local

import "github.com/pkg/errors"

// droppedListSweeper is a volume that deletes its dropped child lists in the
// background while its owner keeps the sweep on.
type droppedListSweeper interface {
	// SetDroppedListSweep turns the sweep on or off.
	SetDroppedListSweep(on bool) error
	// DroppedListSweepStatus reports whether the sweep runs, how many
	// records it deleted since the volume opened, and whether it finished.
	DroppedListSweepStatus() (running bool, deleted uint64, finished bool)
}

// SetDroppedListSweep turns on or off the background deletion of the child
// lists of the account's volume, which must have dropped them, as
// kvtx.Volume.SetDroppedListSweep describes. The volume forgets the switch when
// it closes, so the owner sets it again after each mount.
func (a *ProviderAccount) SetDroppedListSweep(on bool) error {
	s, ok := a.vol.(droppedListSweeper)
	if !ok {
		return errors.New("account volume cannot sweep dropped child lists")
	}
	return s.SetDroppedListSweep(on)
}

// DroppedListSweepStatus reports the account volume's dropped list sweep, as
// kvtx.Volume.DroppedListSweepStatus describes. A volume without one reports
// it stopped.
func (a *ProviderAccount) DroppedListSweepStatus() (running bool, deleted uint64, finished bool) {
	if s, ok := a.vol.(droppedListSweeper); ok {
		return s.DroppedListSweepStatus()
	}
	return false, 0, false
}
