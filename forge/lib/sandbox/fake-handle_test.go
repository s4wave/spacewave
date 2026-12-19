package forge_lib_sandbox_test

import (
	"context"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/net/peer"
)

// fakeHandle implements forge_target.ExecControllerHandle for controller tests.
type fakeHandle struct {
	// execKey identifies the test execution object key.
	execKey string
	// accessStorage optionally supplies a real storage cursor for RootInput tests.
	accessStorage func(ctx context.Context, ref *bucket.ObjectRef, cb func(*bucket_lookup.Cursor) error) error
	// logs records messages passed to WriteLog.
	logs []string
	// outputs records the latest ValueSlice passed to SetOutputs.
	outputs forge_value.ValueSlice
}

// GetExecutionUniqueId returns a synthetic execution identifier.
func (h *fakeHandle) GetExecutionUniqueId() string { return h.execKey }

// GetExecutionObjectKey returns the test execution object key.
func (h *fakeHandle) GetExecutionObjectKey() string { return h.execKey }

// GetExecutionClaimEpoch returns zero for standalone tests.
func (h *fakeHandle) GetExecutionClaimEpoch() uint64 { return 0 }

// GetPeerId returns an empty peer ID for standalone tests.
func (h *fakeHandle) GetPeerId() peer.ID { return "" }

// GetTimestamp returns a fixed, valid execution timestamp for artifact creation.
func (h *fakeHandle) GetTimestamp() *timestamp.Timestamp { return &timestamp.Timestamp{Seconds: 1} }

// AccessStorage invokes accessStorage when configured, or returns nil.
func (h *fakeHandle) AccessStorage(ctx context.Context, ref *bucket.ObjectRef, cb func(*bucket_lookup.Cursor) error) error {
	if h.accessStorage != nil {
		return h.accessStorage(ctx, ref, cb)
	}
	return nil
}

// SetOutputs retains the published outputs for test inspection.
func (h *fakeHandle) SetOutputs(_ context.Context, outps forge_value.ValueSlice, _ bool) error {
	h.outputs = append(forge_value.ValueSlice(nil), outps...)
	return nil
}

// SetWaiting is a no-op for standalone tests.
func (h *fakeHandle) SetWaiting(_ context.Context, _ *forge_target.Waiting) error { return nil }

// WriteLog appends retained output lines.
func (h *fakeHandle) WriteLog(_ context.Context, _ string, msg string) error {
	h.logs = append(h.logs, msg)
	return nil
}

// _ is a type assertion
var _ forge_target.ExecControllerHandle = (*fakeHandle)(nil)
