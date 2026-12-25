package forge_job_ops_test

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	forge_dashboard "github.com/s4wave/spacewave/core/forge/dashboard"
	forge_job_ops "github.com/s4wave/spacewave/core/forge/job"
	space_world_optypes "github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/db/world"
	world_opcheck "github.com/s4wave/spacewave/db/world/opcheck"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	"github.com/s4wave/spacewave/net/peer"
)

// TestForgeOpsReplayAlike checks that the operations that create a Job with
// several tasks store the same World each time they run. A Space replays them
// after a restart, and refuses the author's later writes when the World differs.
func TestForgeOpsReplayAlike(t *testing.T) {
	// Name the author, whom the cluster and the quickstart record.
	p, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	sender, ts := p.GetPeerID(), timestamppb.New(time.Unix(1_800_000_000, 0))

	// Give the Job enough tasks that a random order never repeats by chance.
	var defs []*forge_job_ops.ForgeJobTaskDef
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"} {
		defs = append(defs, &forge_job_ops.ForgeJobTaskDef{Name: name})
	}
	createCluster := func(ctx context.Context, ws world.WorldState) error {
		_, _, err := ws.ApplyWorldOp(ctx, forge_cluster.NewClusterCreateOp("cluster", "default", sender), sender)
		return err
	}

	// Check each operation.
	cases := map[string]world_opcheck.Case{
		"job": {Setup: createCluster, Op: &forge_job_ops.ForgeJobCreateOp{
			JobKey: "job", ClusterKey: "cluster", TaskDefs: defs, Timestamp: ts,
		}},
		"quickstart": {Op: &forge_dashboard.InitForgeQuickstartOp{
			LayoutKey: "forge", DashboardKey: "dashboard", ClusterKey: "cluster", ClusterName: "default",
			SessionPeerId: sender.String(), Timestamp: ts,
		}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			c.Sender, c.LookupOp = sender, space_world_optypes.LookupWorldOp
			world_opcheck.Check(t, c)
		})
	}
}
