package os_workspace_authoring_test

import (
	"context"

	"github.com/aperturerobotics/starpc/srpc"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// memoryAuthoringStream collects WatchAuthoringState messages in tests.
type memoryAuthoringStream struct {
	// Stream embeds srpc.Stream for compile-time satisfaction.
	srpc.Stream
	// ctx controls stream cancellation.
	ctx context.Context
	// ch receives streamed snapshots.
	ch chan *os_workspace.WorkspaceAuthoringState
}

// Context returns the stream cancellation context.
func (m *memoryAuthoringStream) Context() context.Context {
	return m.ctx
}

// Send records one streamed authoring snapshot.
func (m *memoryAuthoringStream) Send(msg *os_workspace.WorkspaceAuthoringState) error {
	m.ch <- msg.CloneVT()
	return nil
}

// SendAndClose sends the final snapshot and marks the stream closed.
func (m *memoryAuthoringStream) SendAndClose(msg *os_workspace.WorkspaceAuthoringState) error {
	if msg != nil {
		m.ch <- msg.CloneVT()
	}
	return nil
}

// _ is a type assertion.
var _ os_workspace.SRPCWorkspaceAuthoringService_WatchAuthoringStateStream = (*memoryAuthoringStream)(nil)
