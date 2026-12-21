package provider_local

import (
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/kvtx"
)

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

// freePageReclaimer is a volume that returns its store's free pages to the
// disk in the background while its owner keeps the reclaim on.
type freePageReclaimer interface {
	// SetFreePageReclaim turns the reclaim on or off.
	SetFreePageReclaim(on bool) error
	// SetFreePageReclaimPace sets the reclaim's pace.
	SetFreePageReclaimPace(pace kvtx.FreePageReclaimPace) error
	// FreePageReclaimStatus reports the reclaim.
	FreePageReclaimStatus() kvtx.FreePageReclaimStats
}

// SetFreePageReclaim turns on or off the return of the free pages of the
// account volume's store to the disk, as kvtx.Volume.SetFreePageReclaim
// describes. The volume forgets the switch when it closes, so the owner sets
// it again after each mount.
func (a *ProviderAccount) SetFreePageReclaim(on bool) error {
	r, ok := a.vol.(freePageReclaimer)
	if !ok {
		return errors.New("account volume cannot return free pages")
	}
	return r.SetFreePageReclaim(on)
}

// SetFreePageReclaimPace sets the pace of the account volume's free page
// reclaim, as kvtx.Volume.SetFreePageReclaimPace describes. The volume forgets
// the pace when it closes, so the owner sets it again after each mount.
func (a *ProviderAccount) SetFreePageReclaimPace(pace kvtx.FreePageReclaimPace) error {
	r, ok := a.vol.(freePageReclaimer)
	if !ok {
		return errors.New("account volume cannot return free pages")
	}
	return r.SetFreePageReclaimPace(pace)
}

// FreePageReclaimStatus reports the account volume's free page reclaim, as
// kvtx.Volume.FreePageReclaimStatus describes. A volume without one reports it
// stopped with the free count unknown.
func (a *ProviderAccount) FreePageReclaimStatus() kvtx.FreePageReclaimStats {
	if r, ok := a.vol.(freePageReclaimer); ok {
		return r.FreePageReclaimStatus()
	}
	return kvtx.FreePageReclaimStats{Free: -1}
}
