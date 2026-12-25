package forge_dashboard

import (
	"crypto/rand"
	"testing"

	timestamppb "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	space_exec_noop "github.com/s4wave/spacewave/core/forge/exec/noop"
	"github.com/s4wave/spacewave/db/world"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_task "github.com/s4wave/spacewave/forge/task"
	identity_world "github.com/s4wave/spacewave/identity/world"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/testbed"
)

// generateQuickstartTestPeerID returns the peer ID of a new Ed25519 key.
func generateQuickstartTestPeerID(t *testing.T) peer.ID {
	// Generate a key and derive its peer ID.
	t.Helper()
	priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

// TestInitForgeQuickstartSeedsExecutableTargets checks that the quickstart
// seeds three tasks that run on the noop exec controller.
func TestInitForgeQuickstartSeedsExecutableTargets(t *testing.T) {
	// Start a testbed World.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Apply the quickstart operation as a new Session peer.
	pid := generateQuickstartTestPeerID(t)
	op := &InitForgeQuickstartOp{
		LayoutKey:     "forge",
		DashboardKey:  "dashboard",
		ClusterKey:    "cluster",
		ClusterName:   "default",
		WorkerKey:     "session-worker",
		SessionPeerId: pid.String(),
		Timestamp:     timestamppb.Now(),
	}
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, op, pid); err != nil {
		t.Fatalf("ApplyWorldOp: %v", err)
	}

	// The sample job holds three tasks.
	taskKeys, err := forge_job.ListJobTasks(ctx, tb.WorldState, "sample-job")
	if err != nil {
		t.Fatalf("ListJobTasks: %v", err)
	}
	if len(taskKeys) != 3 {
		t.Fatalf("expected 3 quickstart tasks, got %d", len(taskKeys))
	}

	// Each task target is enabled and uses the noop controller.
	for _, taskKey := range taskKeys {
		target, _, err := forge_task.LookupTaskTarget(ctx, tb.WorldState, taskKey)
		if err != nil {
			t.Fatalf("LookupTaskTarget(%s): %v", taskKey, err)
		}
		if target.GetExec().GetDisable() {
			t.Fatalf("expected executable target for %s", taskKey)
		}
		if got := target.GetExec().GetController().GetId(); got != space_exec_noop.ConfigID {
			t.Fatalf("expected %s controller for %s, got %q", space_exec_noop.ConfigID, taskKey, got)
		}
	}
}

// TestInitForgeQuickstartHashedPeerID sets up Forge for a Session whose peer ID
// hashes its keys, as every new Session's does.
func TestInitForgeQuickstartHashedPeerID(t *testing.T) {
	// Build the keys of two such Sessions.
	ctx := t.Context()
	_, _, bundle, pid, err := peer.GeneratePQIdentity(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, _, otherBundle, _, err := peer.GeneratePQIdentity(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(bundle *peer.PeerKeyBundle) (world.WorldState, error) {
		tb, err := testbed.Default(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = tb.WorldState.ApplyWorldOp(ctx, &InitForgeQuickstartOp{
			LayoutKey:        "forge",
			DashboardKey:     "dashboard",
			ClusterKey:       "cluster",
			ClusterName:      "default",
			WorkerKey:        "session-worker",
			SessionPeerId:    pid.String(),
			SessionKeyBundle: bundle,
			Timestamp:        timestamppb.Now(),
		}, pid)
		return tb.WorldState, err
	}

	// The Cluster and the Worker link the Session's own keypair.
	ws, err := apply(bundle)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"cluster", "session-worker"} {
		keypairs, _, err := identity_world.CollectObjectKeypairs(ctx, ws, key)
		if err != nil {
			t.Fatal(err)
		}
		if len(keypairs) != 1 || keypairs[0].GetPeerId() != pid.String() || keypairs[0].Validate() != nil {
			t.Fatalf("%s links %v, want the keypair of %s", key, keypairs, pid)
		}
	}

	// The keys of another Session are refused.
	if _, err := apply(otherBundle); err == nil {
		t.Fatal("setup accepted the keys of another Session")
	}
}
