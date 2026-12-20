package os_build_service

import (
	"context"

	"github.com/pkg/errors"
)

// errNotImplemented is returned by newly declared RPCs until their implementation commits land.
var errNotImplemented = errors.New("os/build/service: rpc not yet implemented")

// SubmitPlanBuild persists planning intent in the parent Space World and returns an operation key.
func (s *Service) SubmitPlanBuild(_ context.Context, _ *SubmitPlanBuildRequest) (*SubmitPlanBuildResponse, error) {
	return nil, errNotImplemented
}

// SubmitStartBuild submits a planned BuildOperation idempotently.
func (s *Service) SubmitStartBuild(_ context.Context, _ *SubmitStartBuildRequest) (*SubmitStartBuildResponse, error) {
	return nil, errNotImplemented
}

// WatchBuildOperation streams persisted BuildOperation transitions without polling.
func (s *Service) WatchBuildOperation(_ *WatchBuildOperationRequest, _ SRPCOSBuildService_WatchBuildOperationStream) error {
	return errNotImplemented
}

// WatchBuildTaskLogs streams bounded incremental log lines for a Forge Task.
func (s *Service) WatchBuildTaskLogs(_ *WatchBuildTaskLogsRequest, _ SRPCOSBuildService_WatchBuildTaskLogsStream) error {
	return errNotImplemented
}

// BrowseRunTree lists entries in a verified child-Space UnixFS tree belonging to a build run.
func (s *Service) BrowseRunTree(_ context.Context, _ *BrowseRunTreeRequest) (*BrowseRunTreeResponse, error) {
	return nil, errNotImplemented
}

// ReadRunFile reads a bounded byte slice from a file in a child-Space UnixFS tree.
func (s *Service) ReadRunFile(_ context.Context, _ *ReadRunFileRequest) (*ReadRunFileResponse, error) {
	return nil, errNotImplemented
}
