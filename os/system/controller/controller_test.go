package os_system_controller

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
	os_image "github.com/s4wave/spacewave/os/image"
	os_release "github.com/s4wave/spacewave/os/release"
	os_system "github.com/s4wave/spacewave/os/system"
	os_system_stager "github.com/s4wave/spacewave/os/system/stager"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	"github.com/sirupsen/logrus"
)

// newTestRelease builds a signed os/release and returns it with its image root.
func newTestRelease(t *testing.T, label string) (*os_release.Release, *block.BlockRef) {
	// Generate a throwaway signer and content hash for the fixture label.
	t.Helper()
	_, key, _, err := peer.NewPeerWithGenerateED25519()
	if err != nil {
		t.Fatal(err)
	}
	h, err := hash.Sum(hash.HashType_HashType_SHA256, []byte(label))
	if err != nil {
		t.Fatal(err)
	}

	// Build an ObjectRef carrying a fresh OS image transform.
	tr, err := os_image.NewTransform()
	if err != nil {
		t.Fatal(err)
	}
	root := block.NewBlockRef(h)
	ref := &bucket.ObjectRef{
		RootRef:       root,
		TransformConf: tr,
	}

	// Sign the image reference and wrap it in an os/release object.
	signed, err := os_image.SignImage(key, ref)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := os_release.NewRelease(signed)
	if err != nil {
		t.Fatal(err)
	}
	return rel, root
}

// TestRebootPolicyState verifies AutoLatest, ManualReboot (with immutable root
// binding, monotonic seqno protection, release-change reset, and Trial reset),
// and Pinned policy transitions.
func TestRebootPolicyState(t *testing.T) {
	// AutoLatest (default) never holds reboots and is not pinned.
	le := logrus.NewEntry(logrus.New())
	auto := NewController(le, nil, &os_system.Config{EngineId: "e", ObjectKey: "k"})
	if hold, approved, _ := auto.rebootState(); hold || approved != "" {
		t.Fatalf("expected AutoLatest hold=false approved='', got hold=%v approved=%q", hold, approved)
	}
	if auto.isPinned() {
		t.Fatal("expected AutoLatest not pinned")
	}

	// ManualReboot starts held with no approved target root and rejects empty or
	// absent-release approval requests.
	manual := NewController(le, nil, &os_system.Config{
		EngineId:     "e",
		ObjectKey:    "k",
		RebootPolicy: os_system.RebootPolicy_REBOOT_POLICY_MANUAL,
	})
	relA, rootA := newTestRelease(t, "release-a")
	relB, rootB := newTestRelease(t, "release-b")
	if err := manual.approveReboot(1, "", nil); err == nil {
		t.Fatal("expected empty target_root to be rejected")
	}
	if err := manual.approveReboot(1, "", rootA); err == nil {
		t.Fatal("expected approveReboot without active release to be rejected")
	}

	// Approving the current release A wakes watchers and records root A.
	manual.setAuthoritativeRelease(1, rootA.MarshalString())
	hold, approved, ch := manual.rebootState()
	if !hold || approved != "" {
		t.Fatalf("expected ManualReboot hold=true approved='', got hold=%v approved=%q", hold, approved)
	}
	if err := manual.approveReboot(1, rootA.MarshalString(), rootA); err != nil {
		t.Fatalf("approveReboot(A): %v", err)
	}
	select {
	case <-ch:
	default:
		t.Fatal("expected approveReboot to close reboot wait channel")
	}
	if hold, approved, _ = manual.rebootState(); !hold || approved != rootA.MarshalString() {
		t.Fatalf("expected approved=%q, got hold=%v approved=%q", rootA.MarshalString(), hold, approved)
	}

	// Advancing to release B clears approval for A, and a stale lower-seqno
	// observation of A cannot clobber B or authorize A.
	manual.setAuthoritativeRelease(2, rootB.MarshalString())
	if _, approved, _ = manual.rebootState(); approved != "" {
		t.Fatalf("expected release change to clear approval, got %q", approved)
	}
	if err := manual.approveReboot(1, rootA.MarshalString(), rootA); err == nil {
		t.Fatal("expected stale seqno approveReboot(A) to be rejected after B")
	}
	if err := manual.approveReboot(2, rootB.MarshalString(), rootA); err == nil {
		t.Fatal("expected mismatched approveReboot(A) against B to be rejected")
	}

	// Approving B succeeds; removing the release clears approval; Trial clears approval.
	if err := manual.approveReboot(2, rootB.MarshalString(), rootB); err != nil {
		t.Fatalf("approveReboot(B): %v", err)
	}
	manual.setAuthoritativeRelease(3, "")
	if _, approved, _ = manual.rebootState(); approved != "" {
		t.Fatalf("expected release deletion to clear approval, got %q", approved)
	}
	manual.setAuthoritativeRelease(4, rootB.MarshalString())
	if err := manual.approveReboot(4, rootB.MarshalString(), rootB); err != nil {
		t.Fatalf("approveReboot(B) after re-publish: %v", err)
	}
	manual.setRevision(&os_system_stager.Revision{
		Update: &os_system_stager.Revision_Trial{},
	})
	if _, approved, _ = manual.rebootState(); approved != "" {
		t.Fatalf("expected Trial report to clear approval, got %q", approved)
	}

	// Root-scoped RolledBack: a stale RolledBack(A) must NOT clear approval
	// for newer B, whereas RolledBack(B) clears approval for B.
	if err := manual.approveReboot(4, rootB.MarshalString(), rootB); err != nil {
		t.Fatalf("approveReboot(B) for rollback scope test: %v", err)
	}
	manual.setRevision(&os_system_stager.Revision{
		Update: &os_system_stager.Revision_RolledBack{RolledBack: rootA},
	})
	if _, approved, _ = manual.rebootState(); approved != rootB.MarshalString() {
		t.Fatalf("stale RolledBack(A) cleared newer approval for B: got %q", approved)
	}
	manual.setRevision(&os_system_stager.Revision{
		Update: &os_system_stager.Revision_RolledBack{RolledBack: rootB},
	})
	if _, approved, _ = manual.rebootState(); approved != "" {
		t.Fatalf("matching RolledBack(B) did not clear approval: got %q", approved)
	}

	// Pinned reports isPinned=true, rejects approveReboot, and displays pinned status.
	pinned := NewController(le, nil, &os_system.Config{
		EngineId:     "e",
		ObjectKey:    "k",
		RebootPolicy: os_system.RebootPolicy_REBOOT_POLICY_PINNED,
	})
	if !pinned.isPinned() {
		t.Fatal("expected Pinned policy to report isPinned=true")
	}
	if err := pinned.approveReboot(1, rootA.MarshalString(), rootA); err == nil {
		t.Fatal("expected Pinned policy to reject approveReboot")
	}
	pinned.showRelease(1, relA, nil)
	state, detail, _ := pinned.GetNodeStatus()
	if state != s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE || detail != "pinned" {
		t.Fatalf("expected pinned status ACTIVE/pinned, got %v/%q", state, detail)
	}
	_ = relB
}

// startTestStagerServer boots an in-memory World, a MANUAL os/system controller,
// and an SRPC Unix socket client for WatchRelease / RequestReboot tests.
func startTestStagerServer(t *testing.T, ctx context.Context, releaseKey string) (*world_testbed.Testbed, *Controller, os_system_stager.SRPCStagerClient) {
	// Start an isolated in-memory World testbed.
	t.Helper()
	le := logrus.NewEntry(logrus.New())
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Register a MANUAL os/system controller bound to releaseKey.
	node := NewController(le, tb.Bus, &os_system.Config{
		EngineId:     tb.EngineID,
		ObjectKey:    releaseKey,
		RebootPolicy: os_system.RebootPolicy_REBOOT_POLICY_MANUAL,
	})
	releaseNode, err := tb.Bus.AddController(ctx, node, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseNode)

	// Listen on a short Unix socket served by the os.system fallback invoker.
	// macOS limits sun_path to 104 bytes. Omit the full test name.
	sockDir, err := os.MkdirTemp("", "stage-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "s.sock")
	lis, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lis.Close() })
	srv := srpc.NewServer(srpc.NewMux(os_system.NewInvoker(tb.Bus)))
	go func() {
		for {
			nc, err := lis.Accept()
			if err != nil {
				return
			}
			mc, err := srpc.NewMuxedConn(nc, false, nil)
			if err != nil {
				_ = nc.Close()
				continue
			}
			go func() { _ = srv.AcceptMuxedConn(ctx, mc) }()
		}
	}()

	// Dial an SRPC client over the Unix socket.
	conn, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	client, err := srpc.NewClientWithConn(conn, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tb, node, os_system_stager.NewSRPCStagerClient(client)
}

// TestRequestRebootDelayedAndDeletion verifies that a delayed RequestReboot
// targeting superseded root A is refused after B replaces A, that empty
// requests are refused, and that deleting os/release clears prior approval so
// re-publishing B does not auto-reboot.
func TestRequestRebootDelayedAndDeletion(t *testing.T) {
	// Start the controller and subscribe a WatchRelease stream.
	ctx := t.Context()
	const releaseKey = "os/release"
	tb, _, stagerClient := startTestStagerServer(t, ctx, releaseKey)
	relA, rootA := newTestRelease(t, "delayed-a")
	relB, rootB := newTestRelease(t, "delayed-b")
	strm, err := stagerClient.WatchRelease(ctx, &os_system_stager.WatchReleaseRequest{})
	if err != nil {
		t.Fatal(err)
	}

	// Collect WatchRelease events asynchronously for deterministic assertions.
	events := make(chan *os_system_stager.WatchReleaseResponse, 64)
	go func() {
		defer close(events)
		for {
			ev, err := strm.Recv()
			if err != nil {
				return
			}
			events <- ev
		}
	}()
	waitEvent := func(pred func(*os_system_stager.WatchReleaseResponse) bool, desc string) *os_system_stager.WatchReleaseResponse {
		// Drain WatchRelease events until pred matches or the timeout expires.
		t.Helper()
		deadline := time.After(10 * time.Second)
		for {
			select {
			case ev, ok := <-events:
				if !ok {
					t.Fatalf("WatchRelease ended while waiting for %s", desc)
				}
				if pred(ev) {
					return ev
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %s", desc)
			}
		}
	}

	// Publish A, then replace with B before a delayed RequestReboot(A) arrives.
	if err := os_release.WriteRelease(ctx, tb.WorldState, releaseKey, relA); err != nil {
		t.Fatal(err)
	}
	waitEvent(func(ev *os_system_stager.WatchReleaseResponse) bool {
		return releaseRootString(ev.GetRelease()) == rootA.MarshalString() && ev.GetHoldReboot() && !ev.GetRebootRequested()
	}, "initial held A")
	if err := os_release.WriteRelease(ctx, tb.WorldState, releaseKey, relB); err != nil {
		t.Fatal(err)
	}
	waitEvent(func(ev *os_system_stager.WatchReleaseResponse) bool {
		return releaseRootString(ev.GetRelease()) == rootB.MarshalString() && ev.GetHoldReboot() && !ev.GetRebootRequested()
	}, "held B after replacing A")

	// Reject empty and delayed-A RequestReboot calls; B must stay unapproved.
	if _, err := stagerClient.RequestReboot(ctx, &os_system_stager.RequestRebootRequest{}); err == nil || !strings.Contains(err.Error(), "target_root is required") {
		t.Fatalf("expected target_root required error, got %v", err)
	}
	if _, err := stagerClient.RequestReboot(ctx, &os_system_stager.RequestRebootRequest{TargetRoot: rootA}); err == nil || !strings.Contains(err.Error(), "does not match current release") {
		t.Fatalf("expected root mismatch error for delayed A, got %v", err)
	}

	// Approve B explicitly and verify WatchRelease emits RebootRequested=true for B.
	if _, err := stagerClient.RequestReboot(ctx, &os_system_stager.RequestRebootRequest{TargetRoot: rootB}); err != nil {
		t.Fatalf("RequestReboot(B): %v", err)
	}
	waitEvent(func(ev *os_system_stager.WatchReleaseResponse) bool {
		return releaseRootString(ev.GetRelease()) == rootB.MarshalString() && ev.GetHoldReboot() && ev.GetRebootRequested()
	}, "approved B")

	// Delete os/release: stream clears release, RequestReboot(B) is refused, and
	// re-publishing B starts held again with RebootRequested=false.
	if _, err := tb.WorldState.DeleteObject(ctx, releaseKey); err != nil {
		t.Fatal(err)
	}
	waitEvent(func(ev *os_system_stager.WatchReleaseResponse) bool {
		return releaseRootString(ev.GetRelease()) == "" && !ev.GetRebootRequested()
	}, "empty response on release deletion")
	if _, err := stagerClient.RequestReboot(ctx, &os_system_stager.RequestRebootRequest{TargetRoot: rootB}); err == nil || !strings.Contains(err.Error(), "no active release") {
		t.Fatalf("expected no active release error after deletion, got %v", err)
	}
	if err := os_release.WriteRelease(ctx, tb.WorldState, releaseKey, relB); err != nil {
		t.Fatal(err)
	}
	ev := waitEvent(func(ev *os_system_stager.WatchReleaseResponse) bool {
		return releaseRootString(ev.GetRelease()) == rootB.MarshalString()
	}, "re-published B after deletion")
	if ev.GetRebootRequested() {
		t.Fatal("re-published B inherited stale reboot approval across deletion")
	}
}

// controlledWatchStream implements SRPCStager_WatchReleaseStream so tests can
// pause one watcher behind another to deterministically reproduce out-of-order
// WatchRelease delivery.
type controlledWatchStream struct {
	// srpc.Stream is embedded for unused stream metadata methods.
	srpc.Stream
	// ctx is the stream context.
	ctx context.Context
	// blockFirst pauses the Send call after the first message when non-nil.
	blockAfterFirst chan struct{}
	// mu guards sent.
	mu sync.Mutex
	// sent records every WatchReleaseResponse emitted to this stream.
	sent []*os_system_stager.WatchReleaseResponse
	// notify signals whenever a message is appended to sent.
	notify chan *os_system_stager.WatchReleaseResponse
}

// Context returns the stream's context.
func (s *controlledWatchStream) Context() context.Context { return s.ctx }

// Send records msg and optionally blocks on blockAfterFirst after the first
// delivery so a second watcher can advance ahead of this stream.
func (s *controlledWatchStream) Send(msg *os_system_stager.WatchReleaseResponse) error {
	// Record the emitted response under the mutex.
	s.mu.Lock()
	count := len(s.sent)
	s.sent = append(s.sent, msg)
	s.mu.Unlock()
	select {
	case s.notify <- msg:
	case <-s.ctx.Done():
		return s.ctx.Err()
	}

	// Pause after the first emission if requested so another watcher advances first.
	if count == 0 && s.blockAfterFirst != nil {
		select {
		case <-s.blockAfterFirst:
		case <-s.ctx.Done():
			return s.ctx.Err()
		}
	}
	return nil
}

// SendAndClose records msg as the final stream message.
func (s *controlledWatchStream) SendAndClose(msg *os_system_stager.WatchReleaseResponse) error {
	return s.Send(msg)
}

// SendMsg delegates to Send for typed WatchReleaseResponse messages.
func (s *controlledWatchStream) SendMsg(m any) error {
	return s.Send(m.(*os_system_stager.WatchReleaseResponse))
}

// TestWatchReleaseTwoOutOfOrderWatchers verifies that a lagging WatchRelease
// stream holding stale release A never emits RebootRequested=true when B is
// approved, never clobbers B's approval on the shared controller, and receives
// RebootRequested=true only once it catches up to B.
func TestWatchReleaseTwoOutOfOrderWatchers(t *testing.T) {
	// Start an in-memory World and controller, and publish release A.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const releaseKey = "os/release"
	tb, node, _ := startTestStagerServer(t, ctx, releaseKey)
	relA, rootA := newTestRelease(t, "ooo-a")
	relB, rootB := newTestRelease(t, "ooo-b")
	if err := os_release.WriteRelease(ctx, tb.WorldState, releaseKey, relA); err != nil {
		t.Fatal(err)
	}

	// Construct two direct WatchRelease streams against the same stager:
	// slowStream pauses immediately after receiving A, while fastStream runs freely.
	st := &stager{ctx: ctx, eng: tb.Engine, key: releaseKey, c: node}
	releaseSlow := make(chan struct{})
	slowStream := &controlledWatchStream{
		ctx:             ctx,
		blockAfterFirst: releaseSlow,
		notify:          make(chan *os_system_stager.WatchReleaseResponse, 32),
	}
	fastStream := &controlledWatchStream{
		ctx:    ctx,
		notify: make(chan *os_system_stager.WatchReleaseResponse, 32),
	}
	var wg sync.WaitGroup
	wg.Go(func() { _ = st.WatchRelease(&os_system_stager.WatchReleaseRequest{}, slowStream) })
	wg.Go(func() { _ = st.WatchRelease(&os_system_stager.WatchReleaseRequest{}, fastStream) })
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})

	// Wait for both watchers to receive A (slowStream now blocks with latest=A).
	waitStream := func(ch <-chan *os_system_stager.WatchReleaseResponse, pred func(*os_system_stager.WatchReleaseResponse) bool, desc string) {
		// Drain stream responses until pred matches or the timeout expires.
		t.Helper()
		deadline := time.After(10 * time.Second)
		for {
			select {
			case ev := <-ch:
				if pred(ev) {
					return
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %s", desc)
			}
		}
	}
	waitStream(slowStream.notify, func(ev *os_system_stager.WatchReleaseResponse) bool {
		return releaseRootString(ev.GetRelease()) == rootA.MarshalString() && !ev.GetRebootRequested()
	}, "slowStream A")
	waitStream(fastStream.notify, func(ev *os_system_stager.WatchReleaseResponse) bool {
		return releaseRootString(ev.GetRelease()) == rootA.MarshalString() && !ev.GetRebootRequested()
	}, "fastStream A")

	// Replace A with B, wait for fastStream to observe B, then approve B.
	if err := os_release.WriteRelease(ctx, tb.WorldState, releaseKey, relB); err != nil {
		t.Fatal(err)
	}
	waitStream(fastStream.notify, func(ev *os_system_stager.WatchReleaseResponse) bool {
		return releaseRootString(ev.GetRelease()) == rootB.MarshalString() && !ev.GetRebootRequested()
	}, "fastStream held B")
	if _, err := st.RequestReboot(ctx, &os_system_stager.RequestRebootRequest{TargetRoot: rootB}); err != nil {
		t.Fatalf("RequestReboot(B): %v", err)
	}
	waitStream(fastStream.notify, func(ev *os_system_stager.WatchReleaseResponse) bool {
		return releaseRootString(ev.GetRelease()) == rootB.MarshalString() && ev.GetRebootRequested()
	}, "fastStream approved B")

	// Unblock slowStream while B is already approved; slowStream must catch up
	// to approved B without ever emitting RebootRequested=true for stale A.
	close(releaseSlow)
	waitStream(slowStream.notify, func(ev *os_system_stager.WatchReleaseResponse) bool {
		return releaseRootString(ev.GetRelease()) == rootB.MarshalString() && ev.GetRebootRequested()
	}, "slowStream caught up to approved B")

	// Verify neither watcher ever paired stale A with RebootRequested=true and
	// that controller approval remained pinned to B.
	for name, stream := range map[string]*controlledWatchStream{"slow": slowStream, "fast": fastStream} {
		stream.mu.Lock()
		for i, ev := range stream.sent {
			if releaseRootString(ev.GetRelease()) == rootA.MarshalString() && ev.GetRebootRequested() {
				t.Fatalf("%s watcher emission %d combined stale A with RebootRequested=true", name, i)
			}
		}
		stream.mu.Unlock()
	}
	if _, approved, _ := node.rebootState(); approved != rootB.MarshalString() {
		t.Fatalf("expected controller approved root to stay %q, got %q", rootB.MarshalString(), approved)
	}
}

// TestWatchReleaseAtomicSnapshotVsRequestReboot verifies that watchRelease
// tags every release with the exact World seqno from one read-only snapshot,
// so a concurrent release update from A to B can never tag B with A's seqno
// or allow a delayed RequestReboot(A) to revert currentReleaseRoot to A.
func TestWatchReleaseAtomicSnapshotVsRequestReboot(t *testing.T) {
	// Start an isolated World and MANUAL controller, and publish release A.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const releaseKey = "os/release"
	tb, node, stagerClient := startTestStagerServer(t, ctx, releaseKey)
	relA, rootA := newTestRelease(t, "atomic-a")
	relB, rootB := newTestRelease(t, "atomic-b")
	if err := os_release.WriteRelease(ctx, tb.WorldState, releaseKey, relA); err != nil {
		t.Fatal(err)
	}

	// Capture seqno_A from watchRelease, then publish B and verify watchRelease
	// reports B with a strictly higher seqno_B.
	type obs struct {
		// seqno is the atomic World seqno recorded by watchRelease.
		seqno uint64
		// root is the observed release image root.
		root string
	}
	observed := make(chan obs, 16)
	watchCtx, stopWatch := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() {
		_ = watchRelease(watchCtx, tb.Engine, releaseKey, func(seqno uint64, r *os_release.Release, err error) error {
			if err != nil {
				return nil
			}
			observed <- obs{seqno: seqno, root: releaseRootString(r)}
			return nil
		})
	})
	t.Cleanup(func() {
		stopWatch()
		wg.Wait()
	})

	// Wait for A, then publish B and wait for B with a strictly greater seqno.
	waitObs := func(wantRoot string) obs {
		// Drain observations until wantRoot is reported.
		t.Helper()
		deadline := time.After(10 * time.Second)
		for {
			select {
			case o := <-observed:
				if o.root == wantRoot {
					return o
				}
			case <-deadline:
				t.Fatalf("timed out waiting for watchRelease observation %s", wantRoot)
			}
		}
	}
	obsA := waitObs(rootA.MarshalString())
	if err := os_release.WriteRelease(ctx, tb.WorldState, releaseKey, relB); err != nil {
		t.Fatal(err)
	}
	obsB := waitObs(rootB.MarshalString())
	if obsB.seqno <= obsA.seqno {
		t.Fatalf("expected watchRelease seqno for B (%d) > seqno for A (%d)", obsB.seqno, obsA.seqno)
	}

	// Wait until the controller's own serve() loop records B at obsB.seqno, then
	// replay the exact F1 interleaving: a stale approveReboot(obsA.seqno, A, A)
	// must be rejected and leave currentReleaseRoot at B with no approval.
	deadline := time.After(10 * time.Second)
	for {
		_, detail, statusChanged := node.GetNodeStatus()
		l := node.reboot.Lock()
		curRoot, curSeq, rebootChanged := node.currentReleaseRoot, node.currentReleaseSeqno, l.WaitCh()
		l.Unlock()
		if curRoot == rootB.MarshalString() && curSeq >= obsB.seqno {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("controller never recorded B at seqno>=%d (got root=%q seq=%d detail=%q)", obsB.seqno, curRoot, curSeq, detail)
		case <-statusChanged:
		case <-rebootChanged:
		}
	}
	if err := node.approveReboot(obsA.seqno, rootA.MarshalString(), rootA); err == nil {
		t.Fatal("stale approveReboot(obsA.seqno, A, A) succeeded after B was recorded")
	}
	if _, approved, _ := node.rebootState(); approved != "" {
		t.Fatalf("stale approveReboot left approvedRebootRoot=%q, want empty", approved)
	}

	// Concurrently flip releases while issuing RequestReboot for A and B; no
	// delayed RPC may ever revert currentReleaseRoot to an older seqno.
	var raceWG sync.WaitGroup
	raceWG.Go(func() {
		for i := range 12 {
			rel := relA
			if i%2 == 1 {
				rel = relB
			}
			_ = os_release.WriteRelease(ctx, tb.WorldState, releaseKey, rel)
		}
	})
	raceWG.Go(func() {
		for i := range 12 {
			target := rootA
			if i%2 == 1 {
				target = rootB
			}
			_, _ = stagerClient.RequestReboot(ctx, &os_system_stager.RequestRebootRequest{TargetRoot: target})
		}
	})
	raceWG.Wait()

	// Finish with B authoritative and confirm delayed RequestReboot(A) fails
	// while RequestReboot(B) succeeds cleanly.
	if err := os_release.WriteRelease(ctx, tb.WorldState, releaseKey, relB); err != nil {
		t.Fatal(err)
	}
	if _, err := stagerClient.RequestReboot(ctx, &os_system_stager.RequestRebootRequest{TargetRoot: rootA}); err == nil {
		t.Fatal("expected RequestReboot(A) to fail when B is final authoritative release")
	}
	if _, err := stagerClient.RequestReboot(ctx, &os_system_stager.RequestRebootRequest{TargetRoot: rootB}); err != nil {
		t.Fatalf("expected RequestReboot(B) to succeed: %v", err)
	}
}

// TestControllerServeRestartResetsBeforePublishing verifies F3: when the same
// Controller restarts serve() on a new World engine whose seqno starts lower
// than the previous engine's seqno, resetEngineState() runs BEFORE publishing
// the stager RPC server on the bus so neither stale approval nor a stale seqno
// floor leaks into the new engine lifetime.
func TestControllerServeRestartResetsBeforePublishing(t *testing.T) {
	// Prepare two separate World testbeds and two signed releases A and B.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb1, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb1.Release)
	tb2, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb2.Release)

	const releaseKey = "os/release-restart"
	relA, rootA := newTestRelease(t, "restart-a")
	relB, rootB := newTestRelease(t, "restart-b")

	// Advance tb1's seqno well above tb2's starting seqno and leave A approved.
	for i := range 6 {
		rel := relB
		if i%2 == 1 {
			rel = relA
		}
		if err := os_release.WriteRelease(ctx, tb1.WorldState, releaseKey, rel); err != nil {
			t.Fatal(err)
		}
	}
	if err := os_release.WriteRelease(ctx, tb2.WorldState, releaseKey, relB); err != nil {
		t.Fatal(err)
	}

	// Create one MANUAL Controller on tb1.Bus and serve tb1.Engine first.
	node := NewController(le, tb1.Bus, &os_system.Config{
		EngineId:     tb1.EngineID,
		ObjectKey:    releaseKey,
		RebootPolicy: os_system.RebootPolicy_REBOOT_POLICY_MANUAL,
	})
	serveCtx1, cancel1 := context.WithCancel(ctx)
	serveDone1 := make(chan error, 1)
	go func() { serveDone1 <- node.serve(serveCtx1, tb1.Engine) }()

	// Serve os.system over a Unix socket backed by tb1.Bus.
	sockDir, err := os.MkdirTemp("", "stage-restart-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "s.sock")
	lis, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lis.Close() })
	srv := srpc.NewServer(srpc.NewMux(os_system.NewInvoker(tb1.Bus)))
	go func() {
		for {
			nc, err := lis.Accept()
			if err != nil {
				return
			}
			mc, err := srpc.NewMuxedConn(nc, false, nil)
			if err != nil {
				_ = nc.Close()
				continue
			}
			go func() { _ = srv.AcceptMuxedConn(ctx, mc) }()
		}
	}()
	dialStager := func() os_system_stager.SRPCStagerClient {
		// Dial a fresh SRPC client against the shared bus socket.
		t.Helper()
		conn, err := net.Dial("unix", sockPath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		client, err := srpc.NewClientWithConn(conn, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		return os_system_stager.NewSRPCStagerClient(client)
	}

	// Approve A on engine 1 and verify high seqno + active approval exist.
	client1 := dialStager()
	deadline := time.After(10 * time.Second)
	for {
		if _, err := client1.RequestReboot(ctx, &os_system_stager.RequestRebootRequest{TargetRoot: rootA}); err == nil {
			break
		}
		select {
		case <-deadline:
			t.Fatal("engine 1 never became ready to approve A")
		default:
			_, _, ch := node.GetNodeStatus()
			select {
			case <-ch:
			case <-deadline:
				t.Fatal("engine 1 status timeout")
			}
		}
	}
	l := node.reboot.Lock()
	seq1, approved1 := node.currentReleaseSeqno, node.approvedRebootRoot
	l.Unlock()
	if seq1 < 5 || approved1 != rootA.MarshalString() {
		t.Fatalf("engine 1 state seq=%d approved=%q, want seq>=5 and A", seq1, approved1)
	}

	// Stop engine 1 and immediately restart serve() on fresh engine 2 (lower seqno, release B).
	cancel1()
	<-serveDone1
	serveCtx2, cancel2 := context.WithCancel(ctx)
	serveDone2 := make(chan error, 1)
	go func() { serveDone2 <- node.serve(serveCtx2, tb2.Engine) }()
	t.Cleanup(func() {
		cancel2()
		<-serveDone2
	})

	// Immediately watch and approve B on engine 2; neither stale approval for A
	// nor engine 1's higher seqno floor may leak into engine 2.
	client2 := dialStager()
	var strm os_system_stager.SRPCStager_WatchReleaseClient
	deadline2 := time.After(10 * time.Second)
	for {
		var werr error
		strm, werr = client2.WatchRelease(ctx, &os_system_stager.WatchReleaseRequest{})
		if werr == nil {
			break
		}
		select {
		case <-deadline2:
			t.Fatalf("WatchRelease on engine 2 failed: %v", werr)
		default:
			_, _, ch := node.GetNodeStatus()
			select {
			case <-ch:
			case <-deadline2:
				t.Fatal("engine 2 startup timeout")
			}
		}
	}
	firstResp, err := strm.Recv()
	if err != nil {
		t.Fatalf("engine 2 WatchRelease Recv: %v", err)
	}
	if firstResp.GetRebootRequested() {
		t.Fatalf("engine 2 leaked RebootRequested=true from engine 1 on first frame")
	}
	if _, err := client2.RequestReboot(ctx, &os_system_stager.RequestRebootRequest{TargetRoot: rootB}); err != nil {
		t.Fatalf("RequestReboot(B) on restarted lower-seqno engine 2 failed: %v", err)
	}
	approvedResp, err := strm.Recv()
	if err != nil {
		t.Fatalf("engine 2 WatchRelease Recv after approve: %v", err)
	}
	if !approvedResp.GetRebootRequested() {
		t.Fatalf("expected RebootRequested=true for B on engine 2, got false")
	}
}
