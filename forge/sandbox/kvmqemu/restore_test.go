//go:build !windows

package sandbox_kvmqemu

import (
	"context"
	stderrors "errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	checkpoint "github.com/s4wave/spacewave/forge/sandbox/checkpoint"
	"github.com/s4wave/spacewave/forge/sandbox/sandboxtest"
)

const (
	// restoreWorker is the Worker that hosts the restored sandboxes.
	restoreWorker = "worker/restore"
	// restoreCount is the number of sandboxes restored from one checkpoint.
	restoreCount = 3
)

// runtimeStopper lets the capacity ledger stop sandboxes of a Runtime.
type runtimeStopper struct {
	// rt is the Runtime of the current daemon.
	rt *Runtime
}

// StopRuntime stops rt's sandbox and reports whether its exit is confirmed.
func (s *runtimeStopper) StopRuntime(ctx context.Context, res *forge_runtime.Reservation) (bool, error) {
	receipt, err := s.rt.Stop(ctx, res.GetRuntime().GetId())
	return receipt.GetRuntimeStopped(), err
}

// restoreFixture is one checkpoint of a stopped sandbox and the Worker that
// restores it.
type restoreFixture struct {
	// engine holds the World with the checkpoint and the capacity ledger.
	engine world.Engine
	// config builds the Runtime of each daemon on the host.
	config Config
	// spec is the checkpointed sandbox's spec.
	spec *forge_sandbox.SandboxSpec
	// start is the start request without a runtime ID.
	start forge_sandbox.StartRequest
	// checkpointKey names the checkpoint.
	checkpointKey string
	// ramHash is the digest of the checkpointed RAM.
	ramHash string
}

// newRestoreFixture runs a sandbox, writes state.txt into it, checkpoints it, and
// stops it.
func newRestoreFixture(t *testing.T) *restoreFixture {
	// Open a World with real block storage.
	t.Helper()
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx)
	bucket, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bucket.Release)
	base := sandboxtest.TarRoot(t, map[string]string{"base.txt": "base"})
	t.Cleanup(base.Release)

	// Configure a host whose QEMU is the mock.
	baseDir, err := os.MkdirTemp("/tmp", "sw-kvm-r3-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(baseDir) })
	qemuPath := writeCheckpointQMPMockScript(t, t.TempDir(), false)
	f := &restoreFixture{
		engine: tb.Engine,
		config: Config{
			BaseDir: baseDir,
			ProbeHost: func() HostCapabilities {
				return HostCapabilities{GOOS: "linux", KVMAvailable: true, QemuPath: qemuPath}
			},
			CheckpointStore: &checkpoint.Store{
				WorldEngine:    tb.Engine,
				BlockStore:     bucket.GetBlockStore(),
				BucketTemplate: bucket,
				RAMChunkSize:   64 << 10,
			},
		},
		spec: &forge_sandbox.SandboxSpec{
			IsolationFloor:     forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM,
			NetworkMode:        forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
			Entrypoint:         []string{"/init"},
			MilliCpu:           1000,
			MemoryBytes:        256 << 20,
			StopTimeoutSeconds: 4,
			Backend:            &forge_sandbox.SandboxSpec_KvmQemu{KvmQemu: &forge_sandbox.KvmQemuBackendConfig{QemuPath: qemuPath}},
		},
	}
	f.start = forge_sandbox.StartRequest{RootCursor: base, Spec: f.spec}

	// Run the source sandbox up to the state the checkpoint captures.
	rt := NewRuntimeWithConfig(f.config)
	req := f.start
	req.RuntimeID = "source"
	if _, err := rt.Start(ctx, &req); err != nil {
		t.Fatalf("start the source: %v", err)
	}
	t.Cleanup(func() { _ = rt.StopAll(context.Background()) })
	waitForSocket(t, filepath.Join(baseDir, "source", "qmp.sock"))
	sandboxtest.MustWriteFile(t, ctx, rt.mustLookupInstance(t, "source").overlay.Cursor(), "state.txt", "checkpointed")

	// Checkpoint it, then stop it.
	snap, err := rt.Snapshot(ctx, "source")
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	f.checkpointKey = snap.CheckpointKey
	serial, err := rt.CrashLog("source")
	if err != nil {
		t.Fatal(err)
	}
	f.ramHash = extractMarkerValue(t, string(serial), "QMP_MIGRATE_SENT:")
	if _, err := rt.Stop(ctx, "source"); err != nil {
		t.Fatalf("stop the source: %v", err)
	}
	return f
}

// restoredSandbox is one restored sandbox and the capacity it holds.
type restoredSandbox struct {
	// id is the runtime ID.
	id string
	// reservation is its capacity reservation.
	reservation *forge_runtime.Reservation
	// result is the restore's result.
	result *forge_sandbox.StartResult
	// duration records how long rt.Restore took for this sandbox.
	duration time.Duration
}

// restoreAll restores restoreCount sandboxes at once, each under its own
// reservation of the Worker's capacity.
func (f *restoreFixture) restoreAll(
	t *testing.T,
	rt *Runtime,
	ledger *forge_runtime.WorldRuntimeAdmission,
	claim forge_runtime.WorkerClaimRef,
	epoch uint64,
) []*restoredSandbox {
	// Reserve capacity for each before any of them starts.
	t.Helper()
	ctx := t.Context()
	sandboxes := make([]*restoredSandbox, restoreCount)
	for i := range sandboxes {
		s := &restoredSandbox{id: "restored-" + strconv.Itoa(i)}
		res, err := ledger.ReserveForClaim(ctx, restoreWorker, "exec/"+s.id, &forge_runtime.ResourceRequest{
			MilliCpu: 1000, MemoryBytes: 256 << 20, Backend: forge_sandbox.BackendKvmQemu,
		}, claim, epoch)
		if err != nil {
			t.Fatalf("Reserve: %v", err)
		}
		s.reservation, err = ledger.ActivateForClaim(ctx, res.ObjectKey(), &forge_runtime.BackendRuntimeIdentity{
			Backend: forge_sandbox.BackendKvmQemu, Id: s.id,
		}, claim, epoch)
		if err != nil {
			t.Fatalf("Activate: %v", err)
		}
		sandboxes[i] = s
	}

	// Restore them together.
	errs := make([]error, len(sandboxes))
	var wg sync.WaitGroup
	for i, s := range sandboxes {
		wg.Go(func() {
			req := f.start
			req.RuntimeID = s.id
			startedAt := time.Now()
			s.result, errs[i] = rt.Restore(ctx, &forge_sandbox.RestoreRequest{
				CheckpointKey: f.checkpointKey, ExpectedAbiVersion: abiVersion, Start: &req,
			})
			s.duration = time.Since(startedAt)
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("Restore(%s): %v", sandboxes[i].id, err)
		}
	}
	return sandboxes
}

// reserved returns the Worker's reserved CPU, memory and runtime count.
func (f *restoreFixture) reserved(t *testing.T) (cpu, memory uint64, runtimes uint32) {
	t.Helper()
	if err := world.ExecTransaction(t.Context(), f.engine, false, func(ctx context.Context, ws world.WorldState) error {
		capacity, err := forge_runtime.LookupWorkerCapacity(ctx, ws, restoreWorker)
		cpu, memory, runtimes = capacity.GetMilliCpuReserved(), capacity.GetMemoryBytesReserved(), capacity.GetActiveRuntimeReservations()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return cpu, memory, runtimes
}

// checkReleased fails unless the Worker has all its capacity back and no QEMU of a
// restored sandbox runs.
func (f *restoreFixture) checkReleased(t *testing.T, after string) {
	t.Helper()
	if cpu, memory, runtimes := f.reserved(t); cpu != 0 || memory != 0 || runtimes != 0 {
		t.Fatalf("after %s the Worker still reserves %d mCPU, %d bytes, %d runtimes", after, cpu, memory, runtimes)
	}
	table, err := readProcessTable()
	if err != nil {
		t.Fatal(err)
	}
	for i := range restoreCount {
		if found := findQemu(table, filepath.Join(f.config.BaseDir, "restored-"+strconv.Itoa(i), "qemu.pid")); len(found) != 0 {
			t.Fatalf("after %s QEMU still runs: %+v", after, found)
		}
	}
}

// openLedger claims the Worker and publishes room for exactly restoreCount
// sandboxes.
func (f *restoreFixture) openLedger(t *testing.T, stopper *runtimeStopper) (*forge_runtime.WorldRuntimeAdmission, forge_runtime.WorkerClaimRef, uint64) {
	t.Helper()
	ledger := forge_runtime.NewWorldRuntimeAdmission(f.engine, stopper, time.Minute, time.Minute)
	claim := forge_runtime.WorkerClaimRef{DeviceObjectKey: "device/restore", ClaimID: "daemon-1"}
	capacity, err := ledger.ClaimWorkerCapacity(t.Context(), restoreWorker, claim)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.ObserveWorker(t.Context(), restoreWorker, claim, capacity.GetOwnerEpoch(),
		restoreCount*1000, restoreCount*256<<20, []string{forge_sandbox.BackendKvmQemu}, nil); err != nil {
		t.Fatal(err)
	}
	return ledger, claim, capacity.GetOwnerEpoch()
}

// TestRestoreThreeIsolated restores three sandboxes from one checkpoint at once
// and checks that a write in one reaches neither the others nor the checkpoint.
func TestRestoreThreeIsolated(t *testing.T) {
	// Restore the first three and measure what it costs this process.
	ctx := t.Context()
	f := newRestoreFixture(t)
	stopper := &runtimeStopper{rt: NewRuntimeWithConfig(f.config)}
	t.Cleanup(func() { _ = stopper.rt.StopAll(context.Background()) })
	ledger, claim, epoch := f.openLedger(t, stopper)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	started := time.Now()
	sandboxes := f.restoreAll(t, stopper.rt, ledger, claim, epoch)
	elapsed := time.Since(started)
	runtime.GC()
	runtime.ReadMemStats(&after)
	t.Logf("restored %d sandboxes of %d KiB RAM in %s; daemon heap grew by %d KiB, allocated %d KiB in all",
		restoreCount, testMockRAMSize>>10, elapsed.Round(time.Millisecond),
		(int64(after.HeapAlloc)-int64(before.HeapAlloc))>>10, (after.TotalAlloc-before.TotalAlloc)>>10)
	for _, s := range sandboxes {
		t.Logf("sandbox %s: restore_duration=%s reserved_memory_bytes=%d checkpoint_ram_bytes=%d",
			s.id, s.duration.Round(time.Millisecond), f.spec.GetMemoryBytes(), testMockRAMSize)
	}

	// Each holds its own capacity, and a fourth finds none left.
	if cpu, memory, runtimes := f.reserved(t); cpu != restoreCount*1000 || memory != restoreCount*256<<20 || runtimes != restoreCount {
		t.Fatalf("reserved %d mCPU, %d bytes, %d runtimes for %d sandboxes", cpu, memory, runtimes, restoreCount)
	}
	if _, err := ledger.ReserveForClaim(ctx, restoreWorker, "exec/extra", &forge_runtime.ResourceRequest{
		MilliCpu: 1000, MemoryBytes: 256 << 20, Backend: forge_sandbox.BackendKvmQemu,
	}, claim, epoch); !errors.Is(err, forge_runtime.ErrCapacityExhausted) {
		t.Fatalf("a fourth reservation = %v, want ErrCapacityExhausted", err)
	}

	// Each has the checkpointed RAM and disk, then writes its own files at once
	// with the others.
	errs := make([]error, len(sandboxes))
	var wg sync.WaitGroup
	for i, s := range sandboxes {
		serial, err := stopper.rt.CrashLog(s.id)
		if err != nil {
			t.Fatal(err)
		}
		if got := extractMarkerValue(t, string(serial), "QMP_MIGRATE_INCOMING_RECV:"); got != f.ramHash {
			t.Fatalf("%s received RAM %s, want %s", s.id, got, f.ramHash)
		}
		cursor := stopper.rt.mustLookupInstance(t, s.id).overlay.Cursor()
		if got := sandboxtest.MustReadFile(t, ctx, cursor, "state.txt"); got != "checkpointed" {
			t.Fatalf("%s state.txt = %q, want the checkpointed state", s.id, got)
		}
		wg.Go(func() {
			if errs[i] = sandboxtest.WriteFile(ctx, cursor, "state.txt", "changed by "+s.id); errs[i] == nil {
				errs[i] = sandboxtest.WriteFile(ctx, cursor, s.id, "own file")
			}
		})
	}
	wg.Wait()
	if err := stderrors.Join(errs...); err != nil {
		t.Fatalf("concurrent writes: %v", err)
	}

	// No write crossed over.
	for _, s := range sandboxes {
		cursor := stopper.rt.mustLookupInstance(t, s.id).overlay.Cursor()
		if got := sandboxtest.MustReadFile(t, ctx, cursor, "state.txt"); got != "changed by "+s.id {
			t.Fatalf("%s state.txt = %q after the others wrote theirs", s.id, got)
		}
		for _, other := range sandboxes {
			_, err := sandboxtest.ReadFile(ctx, cursor, other.id)
			if (err == nil) != (other == s) {
				t.Fatalf("%s reading the file of %s: %v", s.id, other.id, err)
			}
		}
	}

	// The checkpoint still restores the original state.
	req := f.start
	req.RuntimeID = "fresh"
	if _, err := stopper.rt.Restore(ctx, &forge_sandbox.RestoreRequest{CheckpointKey: f.checkpointKey, Start: &req}); err != nil {
		t.Fatalf("restore after the branches wrote: %v", err)
	}
	cursor := stopper.rt.mustLookupInstance(t, "fresh").overlay.Cursor()
	if got := sandboxtest.MustReadFile(t, ctx, cursor, "state.txt"); got != "checkpointed" {
		t.Fatalf("checkpoint state.txt = %q after the branches wrote", got)
	}
	if _, err := sandboxtest.ReadFile(ctx, cursor, sandboxes[0].id); err == nil {
		t.Fatal("a branch's file reached the checkpoint")
	}
}

// TestRestoreThreeReleased checks that three restored sandboxes and their capacity
// are released exactly once after a cancel, a crash, and a daemon restart.
func TestRestoreThreeReleased(t *testing.T) {
	// A canceled walk stops each sandbox under its ended context.
	f := newRestoreFixture(t)
	stopper := &runtimeStopper{rt: NewRuntimeWithConfig(f.config)}
	ledger, claim, epoch := f.openLedger(t, stopper)
	release := func(ctx context.Context, s *restoredSandbox) {
		t.Helper()
		receipt, err := ledger.StopAndRelease(ctx, claim, epoch, s.reservation.ObjectKey(), s.reservation.GetGeneration())
		if err != nil || !receipt.GetRuntimeStopped() || !receipt.GetCapacityReleased() {
			t.Fatalf("StopAndRelease(%s) = %+v, %v, want stopped and released", s.id, receipt, err)
		}
	}
	for _, s := range f.restoreAll(t, stopper.rt, ledger, claim, epoch) {
		walk, cancel := context.WithCancel(t.Context())
		cancel()
		if _, _, err := s.result.Wait(walk); err == nil {
			t.Fatalf("%s: Wait returned no error for a canceled walk", s.id)
		}
		release(t.Context(), s)
		release(t.Context(), s)
	}
	f.checkReleased(t, "a cancel")

	// Each sandbox crashes, and its owner learns of it before releasing it.
	for _, s := range f.restoreAll(t, stopper.rt, ledger, claim, epoch) {
		table, err := readProcessTable()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range findQemu(table, filepath.Join(f.config.BaseDir, s.id, "qemu.pid")) {
			if proc, err := os.FindProcess(p.pid); err == nil {
				_ = proc.Kill()
			}
		}
		waitCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		_, _, err = s.result.Wait(waitCtx)
		if waitCtx.Err() != nil {
			t.Fatalf("%s: Wait missed the crash: %v", s.id, err)
		}
		cancel()
		release(t.Context(), s)
	}
	f.checkReleased(t, "a crash")

	// The daemon restarts while all three run: the next one has no memory of them,
	// takes the Worker over, and drains what the ledger recorded.
	f.restoreAll(t, stopper.rt, ledger, claim, epoch)
	stopper.rt = NewRuntimeWithConfig(f.config)
	if denied, err := ledger.StopWorkerReservations(t.Context(), restoreWorker, claim, epoch); denied != nil || err != nil {
		t.Fatalf("StopWorkerReservations after a restart: %v, %v", denied, err)
	}
	f.checkReleased(t, "a daemon restart")
}
