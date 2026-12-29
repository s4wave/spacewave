package backup_flowgraph_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/directive"
	core_backup "github.com/s4wave/spacewave/core/backup"
	backup_flowgraph "github.com/s4wave/spacewave/core/backup/flowgraph"
	"github.com/s4wave/spacewave/db/block"
	block_store_filesegment "github.com/s4wave/spacewave/db/block/store/filesegment"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	cluster_controller "github.com/s4wave/spacewave/forge/cluster/controller"
	"github.com/s4wave/spacewave/forge/testbed"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	worker_controller "github.com/s4wave/spacewave/forge/worker/controller"
	forge_world "github.com/s4wave/spacewave/forge/world"
	"github.com/s4wave/spacewave/identity"
	"github.com/s4wave/spacewave/net/peer"
	peer_controller "github.com/s4wave/spacewave/net/peer/controller"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

const (
	// testClusterKey is the Forge Cluster driving standing backup runs in tests.
	testClusterKey = "cluster/backup-test"
	// testWorkerKey is the Forge Worker executing backup Steps in tests.
	testWorkerKey = "worker/backup-test"
)

// backupFlowgraphEnv holds a real Spacewave Forge + Flowgraph + BackupRunner
// testbed with a controllable clock and restartable daemon controllers.
type backupFlowgraphEnv struct {
	// t is the owning test handle.
	t *testing.T
	// ctx is the test-scoped context with timeout.
	ctx context.Context
	// tb is the live Forge/World testbed.
	tb *testbed.Testbed
	// clock drives the Flowgraph timer EventSourceService deterministically.
	clock *fakeClock
	// homeDir is the simulated Mac home directory backed up by BackupRunner.
	homeDir string
	// runner executes real Mac backup capture passes into tb.Engine.
	runner *core_backup.BackupRunner
	// sender is the testbed Space peer identity.
	sender peer.ID
	// workerPeerID is the Forge Worker peer identity.
	workerPeerID peer.ID
	// graphKey is the standing backup Flowgraph World object key.
	graphKey string
	// runKey is the standing FlowgraphRun World object key.
	runKey string
	// clusterRef holds the active Forge Cluster controller reference.
	clusterRef directive.Reference
	// workerRef holds the active Forge Worker controller reference.
	workerRef directive.Reference
	// runRef holds the active Flowgraph run controller reference.
	runRef directive.Reference
}

// newBackupFlowgraphEnv boots a real World, Forge Cluster/Worker, timer
// EventSourceService ObjectType controller, and Mac BackupRunner wired to exec.
func newBackupFlowgraphEnv(
	t *testing.T,
	start time.Time,
	graphOpts backup_flowgraph.ScheduleGraphOptions,
	buildExec func(runner *core_backup.BackupRunner, homeDir string, clock *fakeClock) *backup_flowgraph.CaptureExecutor,
) *backupFlowgraphEnv {
	t.Helper()

	// Start the real Forge/World testbed with a bounded timeout.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Prepare a realistic Mac home directory with personal files and ~/.spacewave/.
	homeDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(homeDir, "Documents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeDir, "Documents", "notes.txt"), []byte("mac-backup-v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(homeDir, ".spacewave"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(homeDir, ".spacewave", "local.s4wave"), []byte("must-never-recurse"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Register Forge, UnixFS, and Backup World operations and the timer ObjectType.
	clock := newFakeClock(start)
	forgeOpc := world.NewLookupOpController("forge-ops", tb.EngineID, world.NewSchema(forge_world.Types).LookupOp)
	releaseForgeOps, err := tb.Bus.AddController(ctx, forgeOpc, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseForgeOps)
	unixfsOpc := world.NewLookupOpController("unixfs-ops", tb.EngineID, world.NewSchema(unixfs_world.UnixfsTypes).LookupOp)
	releaseUnixfsOps, err := tb.Bus.AddController(ctx, unixfsOpc, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseUnixfsOps)
	releaseScheduleOT, err := tb.Bus.AddController(ctx, backup_flowgraph.NewScheduleObjectTypeController(clock), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseScheduleOT)

	// Wire BackupRunner, CaptureExecutor, CaptureFactory, and flowgraph_run.Factory.
	idxStore := store_kvtx_inmem.NewStore()
	idx := block_store_filesegment.NewIndex(idxStore, nil)
	runner := core_backup.NewBackupRunner(tb.Engine, idx, nil, nil)
	executor := buildExec(runner, homeDir, clock)
	captureFactory, err := backup_flowgraph.NewCaptureFactory(tb.Engine, executor)
	if err != nil {
		t.Fatal(err)
	}
	tb.StaticResolver.AddFactory(captureFactory)
	tb.StaticResolver.AddFactory(flowgraph_run.NewFactory(tb.Bus))

	// Create the Worker peer, Forge Cluster, Worker, MachineProfile, and standing Flowgraph.
	workerPeer, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	keypair, err := identity.NewKeypair(workerPeer.GetPubKey(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	releasePeer, err := tb.Bus.AddController(ctx, peer_controller.NewController(tb.Logger, workerPeer), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releasePeer)
	sender := tb.Volume.GetPeerID()
	if _, _, err := forge_cluster.CreateCluster(ctx, tb.WorldState, testClusterKey, "backup-cluster", workerPeer.GetPeerID(), sender); err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_worker.CreateWorker(ctx, tb.WorldState, testWorkerKey, "backup-worker", []*identity.Keypair{keypair}, sender); err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_cluster.AssignWorkerToCluster(ctx, tb.WorldState, testClusterKey, testWorkerKey, sender); err != nil {
		t.Fatal(err)
	}

	env := &backupFlowgraphEnv{
		t:            t,
		ctx:          ctx,
		tb:           tb,
		clock:        clock,
		homeDir:      homeDir,
		runner:       runner,
		sender:       sender,
		workerPeerID: workerPeer.GetPeerID(),
	}
	env.execTx(func(ctx context.Context, tx world.WorldState) error {
		profileKey := graphOpts.ProfileObjectKey
		if profileKey == "" {
			profileKey = s4wave_backup.DefaultMachineProfileKey
		}
		profile := &s4wave_backup.MachineProfile{
			MachineId:               "mac-test-1",
			MachineName:             "Test MacBook",
			HomeDir:                 homeDir,
			ScheduleIntervalSeconds: uint64((24 * time.Hour).Seconds()),
		}
		if err := s4wave_backup.WriteMachineProfile(ctx, tx, profileKey, profile); err != nil {
			return err
		}
		var ensureErr error
		env.graphKey, env.runKey, ensureErr = backup_flowgraph.EnsureStandingBackupRun(ctx, tx, sender, testClusterKey, graphOpts)
		return ensureErr
	})
	env.startDaemon()
	t.Cleanup(env.stopDaemon)
	return env
}

// startDaemon starts the Forge Cluster, Worker, and Flowgraph run controllers.
func (e *backupFlowgraphEnv) startDaemon() {
	e.t.Helper()
	var err error
	_, e.clusterRef, err = cluster_controller.StartControllerWithConfig(
		e.ctx,
		e.tb.Bus,
		cluster_controller.NewConfig(e.tb.EngineID, testClusterKey, e.workerPeerID),
	)
	if err != nil {
		e.t.Fatal(err)
	}
	_, e.workerRef, err = worker_controller.StartControllerWithConfig(
		e.ctx,
		e.tb.Bus,
		worker_controller.NewConfig(e.tb.EngineID, testWorkerKey, e.workerPeerID, true),
	)
	if err != nil {
		e.t.Fatal(err)
	}
	_, e.runRef, err = flowgraph_run.StartControllerWithConfig(
		e.ctx,
		e.tb.Bus,
		flowgraph_run.NewConfig(e.tb.EngineID, e.runKey),
	)
	if err != nil {
		e.t.Fatal(err)
	}
}

// stopDaemon releases the Flowgraph run, Worker, and Cluster controllers to
// simulate a daemon shutdown while leaving the persisted World intact.
func (e *backupFlowgraphEnv) stopDaemon() {
	if e.runRef != nil {
		e.runRef.Release()
		e.runRef = nil
	}
	if e.workerRef != nil {
		e.workerRef.Release()
		e.workerRef = nil
	}
	if e.clusterRef != nil {
		e.clusterRef.Release()
		e.clusterRef = nil
	}
}

// execTx runs fn inside one committed World write transaction.
func (e *backupFlowgraphEnv) execTx(fn func(ctx context.Context, tx world.WorldState) error) {
	e.t.Helper()
	if err := world.ExecTransaction(e.ctx, e.tb.Engine, true, fn); err != nil {
		e.t.Fatal(err)
	}
}

// readRun reads the standing FlowgraphRun object from the World.
func (e *backupFlowgraphEnv) readRun() *s4wave_flowgraph.FlowgraphRun {
	e.t.Helper()
	obj, found, err := e.tb.WorldState.GetObject(e.ctx, e.runKey)
	defer world.ReleaseObjectState(obj)
	if err != nil || !found {
		e.t.Fatalf("read standing run %q: found=%v err=%v", e.runKey, found, err)
	}
	var run *s4wave_flowgraph.FlowgraphRun
	_, _, err = world.AccessObjectState(e.ctx, obj, false, func(cursor *block.Cursor) error {
		var unmarshalErr error
		run, unmarshalErr = s4wave_flowgraph.UnmarshalFlowgraphRun(e.ctx, cursor)
		return unmarshalErr
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return run
}

// readStatus reads the ScheduleStatus sink object from the World, or nil if absent.
func (e *backupFlowgraphEnv) readStatus(statusKey string) *s4wave_backup.ScheduleStatus {
	e.t.Helper()
	if statusKey == "" {
		statusKey = backup_flowgraph.DefaultStatusObjectKey
	}
	status, err := backup_flowgraph.ReadScheduleStatus(e.ctx, e.tb.WorldState, statusKey)
	if err != nil {
		e.t.Fatal(err)
	}
	return status
}

// waitFor waits on WorldState seqno notifications until done returns true.
func (e *backupFlowgraphEnv) waitFor(what string, done func() bool) {
	e.t.Helper()
	for {
		seqno, err := e.tb.WorldState.GetSeqno(e.ctx)
		if err != nil {
			e.t.Fatal(err)
		}
		if done() {
			return
		}
		if _, err := e.tb.WorldState.WaitSeqno(e.ctx, seqno+1); err != nil {
			e.t.Fatalf("waiting for %s: %v", what, err)
		}
	}
}
