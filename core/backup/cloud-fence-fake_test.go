//go:build !js && !wasm

package core_backup_test

import (
	"context"
	"sync"

	core_backup "github.com/s4wave/spacewave/core/backup"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
)

// fakeCloudFenceChecker implements CloudDurabilityFenceChecker for tests.
type fakeCloudFenceChecker struct {
	// mtx guards statuses and errs.
	mtx sync.Mutex
	// statuses maps sharedObjectID to the returned DurabilityFenceStatus.
	statuses map[string]provider_spacewave.DurabilityFenceStatus
	// errs maps sharedObjectID to a returned check error.
	errs map[string]error
}

// newFakeCloudFenceChecker constructs a fakeCloudFenceChecker.
func newFakeCloudFenceChecker() *fakeCloudFenceChecker {
	return &fakeCloudFenceChecker{
		statuses: make(map[string]provider_spacewave.DurabilityFenceStatus),
		errs:     make(map[string]error),
	}
}

// SetStatus records status and err for sharedObjectID.
func (f *fakeCloudFenceChecker) SetStatus(sharedObjectID string, status provider_spacewave.DurabilityFenceStatus, err error) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	f.statuses[sharedObjectID] = status
	if err != nil {
		f.errs[sharedObjectID] = err
	} else {
		delete(f.errs, sharedObjectID)
	}
}

// CheckDurabilityFence returns the recorded status or ErrDurabilityFenceUnavailable.
func (f *fakeCloudFenceChecker) CheckDurabilityFence(_ context.Context, sharedObjectID string) (provider_spacewave.DurabilityFenceStatus, error) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	if err, ok := f.errs[sharedObjectID]; ok {
		return provider_spacewave.DurabilityFenceStatus{}, err
	}
	status, ok := f.statuses[sharedObjectID]
	if !ok {
		return provider_spacewave.DurabilityFenceStatus{}, provider_spacewave.ErrDurabilityFenceUnavailable
	}
	return status, nil
}

// _ is a type assertion
var _ core_backup.CloudDurabilityFenceChecker = ((*fakeCloudFenceChecker)(nil))
