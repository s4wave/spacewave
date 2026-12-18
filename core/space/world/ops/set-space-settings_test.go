package space_world_ops

import (
	"context"
	"errors"
	"testing"
	"time"

	space_world "github.com/s4wave/spacewave/core/space/world"
	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_command "github.com/s4wave/spacewave/sdk/command"
	"github.com/sirupsen/logrus"
)

// errSettingsLookup is a read failure of the World under a settings op.
var errSettingsLookup = errors.New("settings lookup failure")

// settingsLookupFailWorld is a WorldState whose object lookups fail to read.
type settingsLookupFailWorld struct {
	world.WorldState
}

// GetObject fails as a storage read does.
func (settingsLookupFailWorld) GetObject(context.Context, string) (world.ObjectState, bool, error) {
	return nil, false, errSettingsLookup
}

// applySettingsOp applies op in a write transaction on eng that it discards.
// A non-nil wrap replaces the transaction's World with the one it returns.
func applySettingsOp(
	ctx context.Context,
	t *testing.T,
	eng world.Engine,
	op *SetSpaceSettingsOp,
	sender peer.ID,
	wrap func(world.WorldState) world.WorldState,
) (bool, error) {
	// Open a write transaction and release it before returning.
	t.Helper()
	tx, err := eng.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	// Apply the op to the transaction, or to its replacement.
	var target world.WorldState = tx
	if wrap != nil {
		target = wrap(tx)
	}
	return op.ApplyWorldOp(ctx, logrus.NewEntry(logrus.New()), target, sender)
}

// TestSetSpaceSettingsRefusals pins that the settings op refuses an existing
// object and a keybinding merge it cannot make as a *world.OpRefusedError, and
// that a failed read is not a refusal.
func TestSetSpaceSettingsRefusals(t *testing.T) {
	// Start a storage testbed and a World engine over it.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb, err := hydra_testbed.NewTestbed(ctx, le, hydra_testbed.WithVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	wtb, err := world_testbed.NewTestbed(tb, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	defer wtb.Release()

	// Store Space settings the ops then refuse to replace.
	ws := world.NewEngineWorldState(wtb.Engine, true)
	sender := wtb.Volume.GetPeerID()
	stored := &space_world.SpaceSettings{IndexPath: "files"}
	if _, _, err := SetSpaceSettings(ctx, ws, sender, "", stored, true, time.Now()); err != nil {
		t.Fatal(err)
	}

	// Refuse replacing existing settings without overwrite.
	op := NewSetSpaceSettingsOp("", stored, false, time.Now())
	sysErr, err := applySettingsOp(ctx, t, wtb.Engine, op, sender, nil)
	if sysErr || !world.IsOpRefusedError(err) || !errors.Is(err, world.ErrObjectExists) {
		t.Fatalf("existing settings: sysErr=%v err=%v, want typed ErrObjectExists", sysErr, err)
	}

	// Refuse a keybinding merge whose replacement is malformed.
	op = NewSetSpaceSettingsOp("", &space_world.SpaceSettings{
		KeybindingOverrides: &s4wave_command.KeybindingOverrideSet{
			WebOverrides: []*s4wave_command.KeybindingCommandOverride{{}},
		},
	}, true, time.Now())
	op.ExpectedKeybindingOverridesPresence = &SetSpaceSettingsOp_ExpectedKeybindingOverrides{
		ExpectedKeybindingOverrides: &s4wave_command.KeybindingOverrideSet{},
	}
	sysErr, err = applySettingsOp(ctx, t, wtb.Engine, op, sender, nil)
	if sysErr || !world.IsOpRefusedError(err) || !errors.Is(err, s4wave_command.ErrKeybindingOverrideSetReplacement) {
		t.Fatalf("malformed merge: sysErr=%v err=%v, want typed replacement refusal", sysErr, err)
	}

	// A failed lookup of the stored settings is not a refusal.
	op = NewSetSpaceSettingsOp("", stored, false, time.Now())
	failLookup := func(ws world.WorldState) world.WorldState { return settingsLookupFailWorld{ws} }
	_, err = applySettingsOp(ctx, t, wtb.Engine, op, sender, failLookup)
	if !errors.Is(err, errSettingsLookup) || world.IsOpRefusedError(err) {
		t.Fatalf("lookup failure: err=%v, want the untyped read failure", err)
	}
}
