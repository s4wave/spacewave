//go:build !js && !tinygo

package wizard_resource

import (
	"testing"

	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	wizard "github.com/s4wave/spacewave/sdk/world/wizard"
)

// TestUpdateWizardStateKeepsOtherUpdates updates one wizard through two
// resources opened at the same state, and checks that the second update keeps
// the fields the first one set.
func TestUpdateWizardStateKeepsOtherUpdates(t *testing.T) {
	// Create a wizard.
	const wizardKey = "wizard/canvas/shared"
	ctx := t.Context()
	tb := world_testbed.MustDefault(t, ctx, world_testbed.WithWorldVerbose(false))
	obj, err := tb.WorldState.CreateObject(ctx, wizardKey, nil)
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}

	// Open it twice, without a World watch that would hide a stale state.
	first := NewWizardResource(nil, tb.Engine, wizardKey, nil)
	defer first.Close()
	second := NewWizardResource(nil, tb.Engine, wizardKey, nil)
	defer second.Close()

	// Name it through one and configure it through the other.
	if _, err := first.UpdateWizardState(ctx, &wizard.UpdateWizardStateRequest{Step: 2, Name: "Plan"}); err != nil {
		t.Fatal(err)
	}
	resp, err := second.UpdateWizardState(ctx, &wizard.UpdateWizardStateRequest{Step: -1, HasConfigData: true, ConfigData: []byte("config")})
	if err != nil {
		t.Fatal(err)
	}

	// The response and the object hold both updates.
	want := &wizard.WizardState{Step: 2, Name: "Plan", ConfigData: []byte("config")}
	if !resp.GetState().EqualVT(want) {
		t.Errorf("response state = %v, want %v", resp.GetState(), want)
	}
	got, err := world.LookupObjectBody[wizard.WizardState](ctx, tb.WorldState, wizardKey)
	if err != nil {
		t.Fatal(err)
	}
	if !got.EqualVT(want) {
		t.Errorf("stored state = %v, want %v", got, want)
	}
}
