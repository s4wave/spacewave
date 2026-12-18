package s4wave_wizard

import (
	"testing"
	"time"

	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/sirupsen/logrus"
)

// TestWizardOpRefusals pins that the wizard operations refuse what the
// operation and the World decide as a *world.OpRefusedError.
func TestWizardOpRefusals(t *testing.T) {
	// Start a World over the storage testbed.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb, err := hydra_testbed.NewTestbed(ctx, le, hydra_testbed.WithVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Start the World engine over the storage testbed.
	wtb, err := world_testbed.NewTestbed(tb, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	defer wtb.Release()

	// Open the World state and identify the sender.
	ws := world.NewEngineWorldState(wtb.Engine, true)
	sender := wtb.Volume.GetPeerID()

	// Create a wizard, then refuse creating it again and malformed ops.
	create := NewCreateWizardObjectOp("wizard/refusals-1", "wizard/canvas", "canvas", "canvas/", "Canvas", time.Now())
	if _, _, err := ws.ApplyWorldOp(ctx, create, sender); err != nil {
		t.Fatal(err)
	}
	refused := map[string]world.Operation{
		"create again":          create,
		"create without a type": NewCreateWizardObjectOp("wizard/refusals-2", "", "canvas", "canvas/", "Canvas", time.Now()),
		"ending without a key":  &RecordWizardEndingOp{},
	}
	for name, op := range refused {
		_, _, err := ws.ApplyWorldOp(ctx, op, sender)
		if !world.IsOpRefusedError(err) {
			t.Errorf("%s: err = %v, want *world.OpRefusedError", name, err)
		}
	}
}
