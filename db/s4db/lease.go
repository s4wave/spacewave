package s4db

import (
	"context"
	"hash/fnv"
)

// leaseState tracks the release lifecycle of one Lease under db.bcast.
// The zero value means the lease holds off and has not begun releasing.
type leaseState uint8

const (
	// leaseReleasing means one caller is unlocking off outside db.bcast.
	leaseReleasing leaseState = iota + 1
	// leaseReleased means off is no longer held by this lease or in db.leases.
	leaseReleased
)

// Lease is a named lock held across transactions. One holder at a time, in
// any process, holds a name. The system releases the lock when the holding
// process dies.
type Lease struct {
	// db is the database the lease locks.
	db *DB
	// off is the lease's lock byte.
	off int64

	// state tracks release progress under db.bcast.
	state leaseState
	// err is the result of the release, set before state becomes leaseReleased.
	err error
}

// leaseOff returns the lock byte of the lease name. Two names may share a
// byte. The two names then exclude each other, costing contention but never
// correctness.
func leaseOff(name string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(name))
	return lockLease + int64(h.Sum64()%leaseLocks) // #nosec G115 -- the remainder is below leaseLocks.
}

// TryLease takes the lease name when no other holder has it, reporting false
// when one does. A taken lease sees every process's newest commit: the handle
// tails the log before returning, so a transaction opened under the lease
// reads what the previous holder wrote.
func (db *DB) TryLease(name string) (*Lease, bool, error) {
	// Claim the byte in this handle.
	off := leaseOff(name)
	locked := db.bcast.Lock()
	claimed, err := db.claimLeaseLocked(off)
	locked.Unlock()
	if err != nil || !claimed {
		return nil, false, err
	}

	// Lock it against other processes, then catch up with their commits.
	ok, err := db.s.lock(off, false)
	if err != nil || !ok {
		db.dropLease(off)
		return nil, false, err
	}
	if err := db.refresh(context.Background()); err != nil {
		_ = db.s.unlock(off)
		db.dropLease(off)
		return nil, false, err
	}
	return &Lease{db: db, off: off}, true, nil
}

// WaitLease waits until it holds the lease name, then tails the log as
// TryLease does. When ctx ends while another process holds the name, the
// abandoned wait keeps the name claimed in this handle until the system grants
// the lock, then releases the lock. Close waits for the abandoned wait.
func (db *DB) WaitLease(ctx context.Context, name string) (*Lease, error) {
	// Wait for this handle's holder to release the byte, then claim it.
	off := leaseOff(name)
	err := db.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		return db.claimLeaseLocked(off)
	})
	if err != nil {
		return nil, err
	}

	// Lock the byte in the background so the wait follows ctx.
	db.lockWaits.Add(1)
	locked := make(chan error, 1)
	go func() {
		_, err := db.s.lock(off, true)
		locked <- err
	}()
	select {
	case err := <-locked:
		db.lockWaits.Done()
		if err == nil {
			err = db.refresh(ctx)
		}
		if err != nil {
			_ = db.s.unlock(off)
			db.dropLease(off)
			return nil, err
		}
		return &Lease{db: db, off: off}, nil
	case <-ctx.Done():
	}

	// Release the byte once the abandoned lock returns. The lock belongs to
	// the handle, so the claim stays until then or another waiter here would
	// share the grant.
	go func() {
		defer db.lockWaits.Done()
		if err := <-locked; err == nil {
			_ = db.s.unlock(off)
		}
		db.dropLease(off)
	}()
	return nil, ctx.Err()
}

// claimLeaseLocked claims the lock byte off in this handle, reporting false
// while a lease of the handle holds it. The caller holds bcast.
func (db *DB) claimLeaseLocked(off int64) (bool, error) {
	if db.closed.Load() {
		return false, ErrClosed
	}
	if _, held := db.leases[off]; held {
		return false, nil
	}
	db.leases[off] = struct{}{}
	return true, nil
}

// dropLease drops the claim on off and wakes this handle's waiters.
func (db *DB) dropLease(off int64) {
	locked := db.bcast.Lock()
	delete(db.leases, off)
	locked.Broadcast()
	locked.Unlock()
}

// Release releases the lease. It unlocks the byte outside bcast while
// keeping the handle's claim on off occupied, then deletes the claim and wakes
// this handle's waiters so a woken waiter finds it free. Concurrent calls wait
// until the first release finishes and return the same result. After Close
// the file has dropped the lock, so Release only drops the claim.
func (l *Lease) Release() error {
	// Transition from held to releasing, or wait for an in-flight release to
	// finish before returning its result.
	locked := l.db.bcast.Lock()
	for l.state == leaseReleasing {
		waitCh := locked.WaitCh()
		locked.Unlock()
		<-waitCh
		locked = l.db.bcast.Lock()
	}
	if l.state == leaseReleased {
		err := l.err
		locked.Unlock()
		return err
	}
	if l.db.closed.Load() {
		l.state = leaseReleased
		delete(l.db.leases, l.off)
		locked.Broadcast()
		locked.Unlock()
		return nil
	}
	l.state = leaseReleasing

	// Keep Close waiting until unlock returns so it cannot close the file
	// descriptor while unlock runs outside bcast.
	l.db.lockWaits.Add(1)
	locked.Unlock()

	// Unlock the byte outside bcast while db.leases[l.off] remains occupied.
	unlockErr := l.db.s.unlock(l.off)
	l.db.lockWaits.Done()

	// Record the outcome, drop the claim, and wake waiters.
	locked = l.db.bcast.Lock()
	l.err = unlockErr
	l.state = leaseReleased
	delete(l.db.leases, l.off)
	locked.Broadcast()
	locked.Unlock()
	return unlockErr
}
