//go:build !js

package resource_world_test

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	device_policy "github.com/s4wave/spacewave/core/device/policy"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_space_bridge "github.com/s4wave/spacewave/sdk/space/bridge"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/sirupsen/logrus"
)

// logCaptureHook records formatted log entries so tests can verify no raw
// keys, credentials, or bodies are ever logged.
type logCaptureHook struct {
	buf bytes.Buffer
}

// Levels returns all logrus levels.
func (*logCaptureHook) Levels() []logrus.Level {
	return logrus.AllLevels
}

// Fire appends the rendered log entry to buf.
func (h *logCaptureHook) Fire(e *logrus.Entry) error {
	if s, err := e.String(); err == nil {
		h.buf.WriteString(s)
	}
	return nil
}

// collectBodyStream collects all pages emitted by WorldStateResource.GetObjectBodiesBatch.
type collectBodyStream struct {
	s4wave_world.SRPCWorldStateResourceService_GetObjectBodiesBatchStream
	ctx   context.Context
	pages []*s4wave_world.GetObjectBodiesBatchResponse
}

// Context returns the stream context.
func (s *collectBodyStream) Context() context.Context {
	return s.ctx
}

// Send appends resp to pages.
func (s *collectBodyStream) Send(resp *s4wave_world.GetObjectBodiesBatchResponse) error {
	s.pages = append(s.pages, resp)
	return nil
}

// TestObjectBodyReuseTrackerSeparatesSubscribersAndNeverLogsSecrets verifies
// that bounded process-local reuse counters distinguish same-subscriber
// same-snapshot repeats, same-subscriber cross-snapshot repeats, and
// cross-subscriber shared reads, bound map memory with eviction, and never log
// or expose raw object keys, credentials, or bodies.
func TestObjectBodyReuseTrackerSeparatesSubscribersAndNeverLogsSecrets(t *testing.T) {
	// Capture all log output from the World and Resource layers.
	ctx := t.Context()
	logger := logrus.New()
	hook := &logCaptureHook{}
	logger.AddHook(hook)
	le := logrus.NewEntry(logger)

	// Start an in-memory World engine with secret-marked keys and payloads.
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	engine := tb.Engine

	const (
		secretKey1  = "secret/api-key-DO-NOT-LOG-1"
		secretKey2  = "secret/api-key-DO-NOT-LOG-2"
		secretBody1 = "plaintext-body-DO-NOT-LOG-ALPHA"
		secretBody2 = "plaintext-body-DO-NOT-LOG-BETA"
		secretCred  = "bearer-credential-DO-NOT-LOG"
	)
	seedTypedObject(ctx, t, engine, secretKey1, "type/secret", []byte(secretBody1))
	seedTypedObject(ctx, t, engine, secretKey2, "type/secret", []byte(secretBody2))

	// Mount two distinct subscribers (EngineResources) sharing one bounded tracker.
	tracker := resource_world.NewObjectBodyReuseTracker(16)
	mountSubA := resource_world.NewMount(le, nil, nil,
		resource_world.WithSpaceID("space-"+secretCred),
		resource_world.WithObjectBodyReuseTracker(tracker),
	)
	mountSubB := resource_world.NewMount(le, nil, nil,
		resource_world.WithSpaceID("space-"+secretCred),
		resource_world.WithObjectBodyReuseTracker(tracker),
	)
	engResA := mountSubA.NewEngineResource(engine, nil)
	defer engResA.Close()
	engResB := mountSubB.NewEngineResource(engine, nil)
	defer engResB.Close()

	// Helper to call GetObjectBodiesBatch on a read-only WorldStateResource.
	readBatch := func(mount *resource_world.Mount, ws world.WorldState, keys []string) {
		t.Helper()
		res := mount.NewWorldStateResource(ws)
		defer res.Close()
		strm := &collectBodyStream{ctx: ctx}
		if err := res.GetObjectBodiesBatch(&s4wave_world.GetObjectBodiesBatchRequest{ObjectKeys: keys}, strm); err != nil {
			t.Fatalf("GetObjectBodiesBatch: %v", err)
		}
	}

	// Open a pinned snapshot for Subscriber A and read twice at the same seqno.
	tx1, err := engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	resA1 := mountSubA.NewWorldStateResource(tx1)
	strm1 := &collectBodyStream{ctx: ctx}
	if err := resA1.GetObjectBodiesBatch(&s4wave_world.GetObjectBodiesBatchRequest{ObjectKeys: []string{secretKey1, secretKey2}}, strm1); err != nil {
		tx1.Discard()
		resA1.Close()
		t.Fatal(err)
	}
	// Repeat on the exact same WorldStateResource & snapshot seqno.
	strm2 := &collectBodyStream{ctx: ctx}
	if err := resA1.GetObjectBodiesBatch(&s4wave_world.GetObjectBodiesBatchRequest{ObjectKeys: []string{secretKey1}}, strm2); err != nil {
		tx1.Discard()
		resA1.Close()
		t.Fatal(err)
	}
	resA1.Close()
	tx1.Discard()

	// Commit an unrelated object so World seqno advances while secretKey1 stays unchanged.
	seedTypedObject(ctx, t, engine, "other/unrelated", "type/other", []byte("unrelated"))

	// Subscriber A reads secretKey1 again at the newer World seqno via a second
	// snapshot bound to the same EngineResource subscriber identity.
	tx2, err := engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate EngineResource reusing its subscriberID across snapshots by
	// calling RecordRequest/RecordPage via TxResource from engResA or reading
	// through the same WorldStateResource over engineWorldState.
	resALive := mountSubA.NewWorldStateResource(world.NewEngineWorldState(engine, false))
	strm3 := &collectBodyStream{ctx: ctx}
	if err := resALive.GetObjectBodiesBatch(&s4wave_world.GetObjectBodiesBatchRequest{ObjectKeys: []string{secretKey1}}, strm3); err != nil {
		tx2.Discard()
		resALive.Close()
		t.Fatal(err)
	}
	// Advance seqno again and re-read on resALive (same subscriber, new snapshot).
	seedTypedObject(ctx, t, engine, "other/unrelated2", "type/other", []byte("unrelated2"))
	strm4 := &collectBodyStream{ctx: ctx}
	if err := resALive.GetObjectBodiesBatch(&s4wave_world.GetObjectBodiesBatchRequest{ObjectKeys: []string{secretKey1}}, strm4); err != nil {
		tx2.Discard()
		resALive.Close()
		t.Fatal(err)
	}
	resALive.Close()

	// Subscriber B reads secretKey1 (different subscriber reading same rev & bytes).
	readBatch(mountSubB, tx2, []string{secretKey1})
	tx2.Discard()

	// Check the reuse breakdown.
	snap := tracker.Snapshot()
	if snap.SameSubscriberSameSnapshotRepeats < 1 {
		t.Fatalf("expected >= 1 same-subscriber same-snapshot repeat, got %+v", snap)
	}
	if snap.SameSubscriberCrossSnapshotRepeats < 1 {
		t.Fatalf("expected >= 1 same-subscriber cross-snapshot repeat, got %+v", snap)
	}
	if snap.CrossSubscriberSameRevRepeats < 1 || snap.CrossSubscriberSameBytesRepeats < 1 {
		t.Fatalf("expected cross-subscriber rev and bytes repeats, got %+v", snap)
	}
	if snap.SameSubscriberUnchangedBytes == 0 || snap.CrossSubscriberSharedBytes == 0 {
		t.Fatalf("expected nonzero reuse byte counters, got %+v", snap)
	}

	// Verify bounded eviction triggers when > cap keys are recorded.
	for i := range 24 {
		k := fmt.Sprintf("evict/obj/%02d", i)
		seedTypedObject(ctx, t, engine, k, "type/evict", []byte(fmt.Sprintf("payload-%02d", i)))
	}
	tx3, err := engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	evictKeys := make([]string, 24)
	for i := range evictKeys {
		evictKeys[i] = fmt.Sprintf("evict/obj/%02d", i)
	}
	readBatch(mountSubA, tx3, evictKeys)
	tx3.Discard()
	if tracker.Snapshot().Evictions == 0 {
		t.Fatalf("expected bounded tracker evictions > 0, got %+v", tracker.Snapshot())
	}

	// Verify NO sensitive sentinel strings appeared in any logs or formatted snapshot.
	combined := hook.buf.String() + fmt.Sprintf("%+v", tracker.Snapshot())
	for _, forbidden := range []string{secretKey1, secretKey2, secretBody1, secretBody2, secretCred} {
		if strings.Contains(combined, forbidden) {
			t.Fatalf("sensitive material %q leaked into logs or reuse snapshot", forbidden)
		}
	}
}

// TestScopedObjectBodyCursorEnforcesAuthorizationAndScopeChanges verifies that
// Mechanism A (conditional skip and WatchChanges cursor) enforces WorldReadScope,
// refuses out-of-scope keys even when other keys are cached, refuses keys whose
// type moves out of scope, and stops immediately on lease revocation.
func TestScopedObjectBodyCursorEnforcesAuthorizationAndScopeChanges(t *testing.T) {
	// Seed allowed and disallowed objects on an in-memory World engine.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	engine := tb.Engine

	seedTypedObject(ctx, t, engine, "goals/public/g1", "type/goal", []byte("goal-body-1"))
	seedTypedObject(ctx, t, engine, "goals/public/g2", "type/goal", []byte("goal-body-2"))
	seedTypedObject(ctx, t, engine, "secrets/private/s1", "type/secret", []byte("secret-body-1"))

	// Create a read-scoped engine permitting only type/goal under goals/public/.
	leaseCtx, cancelLease := context.WithCancelCause(ctx)
	defer cancelLease(nil)
	scopes := []*device_policy.WorldReadScope{
		{TypeId: "type/goal", KeyPrefix: "goals/public/"},
	}
	scopedEngine := resource_world.NewReadScopedEngine(leaseCtx, engine, scopes)

	// Warm ObjectBodyCursor on allowed keys via ReadState.
	cursor := world.NewObjectBodyCursor(scopedEngine, 1<<20)
	tx1, err := scopedEngine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	bodies, err := cursor.ReadState(ctx, tx1, []string{"goals/public/g1", "goals/public/g2"})
	tx1.Discard()
	if err != nil || len(bodies) != 2 || string(bodies[0].Body) != "goal-body-1" || string(bodies[1].Body) != "goal-body-2" {
		t.Fatalf("initial scoped ReadState = (%v, %v)", bodies, err)
	}

	// Requesting a disallowed key alongside cached allowed keys MUST fail with unbridged.
	tx2, err := scopedEngine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = cursor.ReadState(ctx, tx2, []string{"goals/public/g1", "secrets/private/s1"})
	tx2.Discard()
	if code := s4wave_space_bridge.ErrorCode(err); code != s4wave_space_bridge.ErrCodeUnbridged {
		t.Fatalf("mixed out-of-scope ReadState err = %v (code %q), want %q", err, code, s4wave_space_bridge.ErrCodeUnbridged)
	}

	// Moving goals/public/g2 to a disallowed type MUST cause ReadState to fail with unbridged.
	if err := world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		return world_types.SetObjectType(ctx, ws, "goals/public/g2", "type/secret")
	}); err != nil {
		t.Fatal(err)
	}
	tx3, err := scopedEngine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = cursor.ReadState(ctx, tx3, []string{"goals/public/g1", "goals/public/g2"})
	tx3.Discard()
	if code := s4wave_space_bridge.ErrorCode(err); code != s4wave_space_bridge.ErrCodeUnbridged {
		t.Fatalf("demoted-type ReadState err = %v (code %q), want %q", err, code, s4wave_space_bridge.ErrCodeUnbridged)
	}

	// Watch on allowed key g1 must immediately exit with revoked when leaseCtx cancels.
	watchDone := make(chan error, 1)
	firstSeen := make(chan struct{})
	watchCursor := world.NewObjectBodyCursor(scopedEngine, 1<<20)
	go func() {
		once := false
		watchDone <- watchCursor.Watch(ctx, []string{"goals/public/g1"}, func(_ uint64, got []*world.ObjectBody) error {
			if !once {
				once = true
				close(firstSeen)
			}
			return nil
		})
	}()
	select {
	case <-firstSeen:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for initial Watch callback")
	}
	cancelLease(s4wave_space_bridge.NewError(s4wave_space_bridge.ErrCodeRevoked, "lease revoked"))
	select {
	case err := <-watchDone:
		if code := s4wave_space_bridge.ErrorCode(err); code != s4wave_space_bridge.ErrCodeRevoked {
			t.Fatalf("Watch after lease revoke err = %v (code %q), want %q", err, code, s4wave_space_bridge.ErrCodeRevoked)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Watch to stop after lease revoke")
	}
}
