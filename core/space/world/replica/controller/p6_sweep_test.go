package space_world_replica_controller

import (
	"context"
	"testing"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/sobject"
	space_world_replica "github.com/s4wave/spacewave/core/space/world/replica"
)

func TestReconcilerObserveHandlesNilStateSnapshot(t *testing.T) {
	soID := "space-nil-snap"
	list := ccontainer.NewCContainer(&sobject.SharedObjectList{
		SharedObjects: []*sobject.SharedObjectListEntry{
			{
				Ref: &sobject.SharedObjectRef{
					ProviderResourceRef: &provider.ProviderResourceRef{Id: soID},
				},
			},
		},
	})
	r := &reconciler{
		c: &Controller{
			conf: &space_world_replica.Config{
				Spec: &space_world_replica.ReplicaSpec{SharedObjectId: soID},
			},
			local: "local-peer",
		},
		list: list,
		mount: &mount{
			state: ccontainer.NewCContainer[sobject.SharedObjectStateSnapshot](nil),
		},
	}

	obs, err := r.observe(context.Background())
	if err != nil {
		t.Fatalf("observe returned error on nil snapshot: %v", err)
	}
	if obs == nil || obs.Ownership != nil {
		t.Fatalf("unexpected observation for nil snapshot: %+v", obs)
	}
}
