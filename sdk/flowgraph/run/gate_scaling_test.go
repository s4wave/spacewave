package flowgraph_run

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_lib_util_presence "github.com/s4wave/spacewave/forge/lib/util/presence"
	target_json "github.com/s4wave/spacewave/forge/target/json"
	"github.com/s4wave/spacewave/forge/testbed"
	forge_world "github.com/s4wave/spacewave/forge/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// countingGateWorldState wraps world.WorldState to count exact lookups of gateKey.
type countingGateWorldState struct {
	world.WorldState
	// gateKey is the FlowgraphGate object key being counted.
	gateKey string
	// gateReads counts every GetObject / GetObjectBodiesBatchPage call touching gateKey.
	gateReads int
}

// GetObject increments gateReads whenever key matches gateKey.
func (c *countingGateWorldState) GetObject(ctx context.Context, key string) (world.ObjectState, bool, error) {
	if key == c.gateKey {
		c.gateReads++
	}
	return c.WorldState.GetObject(ctx, key)
}

// GetObjectBodiesBatchPage increments gateReads whenever any requested key matches gateKey.
func (c *countingGateWorldState) GetObjectBodiesBatchPage(
	ctx context.Context,
	keys []string,
	limit int,
) ([]*world.ObjectBody, uint32, uint64, error) {
	for _, key := range keys {
		if key == c.gateKey {
			c.gateReads++
		}
	}
	return c.WorldState.GetObjectBodiesBatchPage(ctx, keys, limit)
}

// TestFlowgraphGateMemoizedLookupScaling runs advance at two sizes (K = 10 and
// K = 100 waiting keyed arrivals behind one FlowgraphGate) and proves both
// parking closed branches and releasing opened branches perform exactly 1
// World lookup of FlowgraphGate per advance call.
func TestFlowgraphGateMemoizedLookupScaling(t *testing.T) {
	for _, k := range []int{10, 100} {
		t.Run("K="+strconv.Itoa(k), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			tb, err := testbed.Default(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tb.Release()
			tb.StaticResolver.AddFactory(forge_lib_util_presence.NewFactory(tb.Bus))
			opc := world.NewLookupOpController("forge-ops", tb.EngineID, world.NewSchema(forge_world.Types).LookupOp)
			releaseOps, err := tb.Bus.AddController(ctx, opc, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer releaseOps()

			sender := tb.Volume.GetPeerID()
			const (
				clusterKey = "cluster/scale"
				graphKey   = "flowgraph/scale"
				runKey     = "flowgraph-run/scale"
				gateKey    = "gates/pool-scale"
			)
			if _, _, err := forge_cluster.CreateCluster(ctx, tb.WorldState, clusterKey, "scale", sender, sender); err != nil {
				t.Fatal(err)
			}

			// Create a keyed gated Step and seed a closed FlowgraphGate.
			target, err := target_json.ResolveYAML(ctx, tb.Bus, []byte(`
outputs:
  - name: "done"
    outputType: OutputType_EXEC
    execOutput: "done"
exec:
  controller:
    id: forge/lib/util/presence
    config:
      path: "/nonexistent"
      presentOutput: "done"
      absentOutput: "done"
`))
			if err != nil {
				t.Fatal(err)
			}
			if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
				if _, err := s4wave_flowgraph.UpsertFlowgraphGate(ctx, tx, gateKey, &s4wave_flowgraph.FlowgraphGate{
					Open: false, Reason: "reserve curve closed",
				}); err != nil {
					return err
				}
				op := &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: graphKey, Name: "scale"}
				if _, err := op.ApplyWorldOp(ctx, nil, tx, sender); err != nil {
					return err
				}
				_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, graphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
					SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
						"review": {
							TypeId: s4wave_flowgraph.StepNodeTypeID,
							Ports: []*s4wave_flowgraph.FlowgraphPort{
								{Name: "in", Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT, TypeId: "activation"},
								{Name: "done", Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT, TypeId: "activation"},
							},
							StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{
								Target:        target,
								Keyed:         true,
								GateObjectKey: gateKey,
							}},
						},
					},
				})
				if err != nil {
					return err
				}
				if err := StartRun(ctx, tx, sender, runKey, graphKey, clusterKey, nil); err != nil {
					return err
				}

				// Seed K distinct keyed arrivals waiting on the gated Step.
				obj, err := world.MustGetObject(ctx, tx, runKey)
				if err != nil {
					return err
				}
				defer world.ReleaseObjectState(obj)
				_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
					run, uErr := s4wave_flowgraph.UnmarshalFlowgraphRun(ctx, cursor)
					if uErr != nil {
						return uErr
					}
					run.Arrivals = make([]*s4wave_flowgraph.FlowgraphArrival, k)
					for i := range k {
						run.Arrivals[i] = &s4wave_flowgraph.FlowgraphArrival{
							NodeId: "review",
							Port:   "in",
							Key:    "cand-" + strconv.Itoa(i),
							Source: &s4wave_flowgraph.FlowgraphArrival_Event{
								Event: &s4wave_flowgraph.FlowgraphEvent{ObjectKey: gateKey, EventId: "e-" + strconv.Itoa(i)},
							},
						}
					}
					cursor.SetBlock(run, true)
					return nil
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}

			// 1. Advance with closed gate: all K keys park with EXACTLY 1 FlowgraphGate read.
			var closedReads int
			if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
				counter := &countingGateWorldState{WorldState: tx, gateKey: gateKey}
				if _, err := advance(ctx, counter, runKey); err != nil {
					return err
				}
				closedReads = counter.gateReads
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if closedReads != 1 {
				t.Fatalf("K=%d closed-gate advance performed %d gate lookups, want exactly 1", k, closedReads)
			}
			paused, _, err := s4wave_flowgraph.ReadFlowgraphRun(ctx, tb.WorldState, runKey)
			if err != nil {
				t.Fatal(err)
			}
			if len(paused.GetPausedBranches()) != k {
				t.Fatalf("K=%d paused branches = %d, want %d", k, len(paused.GetPausedBranches()), k)
			}

			// 2. Open gate and advance: all K keys release and activate with EXACTLY 1 gate read.
			var openReads int
			if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
				if _, err := s4wave_flowgraph.UpsertFlowgraphGate(ctx, tx, gateKey, &s4wave_flowgraph.FlowgraphGate{
					Open: true, Reason: "reserve curve open",
				}); err != nil {
					return err
				}
				counter := &countingGateWorldState{WorldState: tx, gateKey: gateKey}
				if _, err := advance(ctx, counter, runKey); err != nil {
					return err
				}
				openReads = counter.gateReads
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if openReads != 1 {
				t.Fatalf("K=%d open-gate advance performed %d gate lookups, want exactly 1", k, openReads)
			}
			resumed, _, err := s4wave_flowgraph.ReadFlowgraphRun(ctx, tb.WorldState, runKey)
			if err != nil {
				t.Fatal(err)
			}
			if len(resumed.GetPausedBranches()) != 0 || len(resumed.GetActivations()) != k {
				t.Fatalf("K=%d resumed state: paused=%d activations=%d, want 0 and %d",
					k, len(resumed.GetPausedBranches()), len(resumed.GetActivations()), k)
			}
		})
	}
}

// _ is a type assertion.
var _ world.WorldState = (*countingGateWorldState)(nil)
