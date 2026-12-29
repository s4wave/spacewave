//go:build !js

package spacewave_cli

import (
	"context"
	"sync"

	backup_restore "github.com/s4wave/spacewave/core/backup/restore"
)

// fakeDeviceRetirer records RetireDevice invocations for CLI restore tests.
type fakeDeviceRetirer struct {
	// mtx guards retiredSpaceIDs and retiredKeys.
	mtx sync.Mutex
	// retiredSpaceIDs stores each spaceID passed to RetireDevice.
	retiredSpaceIDs []string
	// retiredKeys stores each deviceObjectKey passed to RetireDevice.
	retiredKeys []string
}

// RetireDevice records the retirement call without touching a daemon.
func (f *fakeDeviceRetirer) RetireDevice(_ context.Context, spaceID, deviceObjectKey string) error {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	f.retiredSpaceIDs = append(f.retiredSpaceIDs, spaceID)
	f.retiredKeys = append(f.retiredKeys, deviceObjectKey)
	return nil
}

// Count returns how many times RetireDevice was called.
func (f *fakeDeviceRetirer) Count() int {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	return len(f.retiredKeys)
}

// Last returns the most recently retired (spaceID, deviceObjectKey) pair.
func (f *fakeDeviceRetirer) Last() (string, string) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	if len(f.retiredKeys) == 0 {
		return "", ""
	}
	n := len(f.retiredKeys) - 1
	return f.retiredSpaceIDs[n], f.retiredKeys[n]
}

// _ is a type assertion
var _ backup_restore.DeviceRetirer = ((*fakeDeviceRetirer)(nil))
