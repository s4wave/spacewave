//go:build !js

package spacewave_cli

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/aperturerobotics/cli"
	"github.com/sirupsen/logrus"

	cli_entrypoint "github.com/s4wave/spacewave/bldr/cli/entrypoint"
	storage_native "github.com/s4wave/spacewave/bldr/storage/native"
	cli_frees "github.com/s4wave/spacewave/cmd/spacewave/cli/frees"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/block/refscan"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
)

// freesStart loads the intent under root as a serve start with the given
// flag values would, and returns the switch or the start's error.
func freesStart(t *testing.T, root string, on, off []string, set func(*CollectorFrees)) (*CollectorFrees, error) {
	t.Helper()
	f := NewCollectorFrees()
	for _, name := range on {
		if err := f.volumes.Set(name); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range off {
		if err := f.off.Set(name); err != nil {
			t.Fatal(err)
		}
	}
	if set != nil {
		set(f)
	}
	return f, f.Load(root)
}

// freesOn reports whether f turns frees on for the Volume file at path, and
// the recount rollback it sets.
func freesOn(f *CollectorFrees, path string) (bool, bool) {
	conf := freesConf(f, path)
	return conf.GetCollectorFrees(), conf.GetCollectorRecountOnRewrite()
}

// freesConf returns the store config f sets for the Volume file at path.
func freesConf(f *CollectorFrees, path string) *store_kvtx.Config {
	conf := &volume_s4db.Config{Path: path}
	f.ConfigureVolume("", conf)
	return conf.GetStoreConfig()
}

// TestCollectorFreesIntent checks that the frees choice survives starts
// without flags, that an explicit off survives too, and that a refused start
// leaves the stored choice as it was. A start that silently turns frees off
// costs a recount of the whole Volume at the next switch-on, and one that
// silently turns them on frees a Volume the operator contained.
func TestCollectorFreesIntent(t *testing.T) {
	root := t.TempDir()
	main := filepath.Join(root, "main"+storage_native.VolumeExt)
	other := filepath.Join(root, "other"+storage_native.VolumeExt)
	for _, path := range []string{main, other} {
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	readIntent := func() []byte {
		data, err := os.ReadFile(cli_frees.FilePath(root))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	le := logrus.NewEntry(logrus.New())

	// No file: every Volume keeps frees off, and nothing is written.
	f, err := freesStart(t, root, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if on, _ := freesOn(f, main); on {
		t.Fatal("frees on with no intent")
	}
	if _, err := os.Stat(cli_frees.FilePath(root)); !os.IsNotExist(err) {
		t.Fatalf("intent written by a start without flags: %v", err)
	}
	if err := f.Check(le, t.TempDir()); err == nil {
		t.Fatal("bus root other than the empty intent's accepted")
	}

	// Name main with the recount and peer-held rollbacks, then restart
	// without flags.
	rollbacks := func(f *CollectorFrees) { f.recountOnRewrite, f.peerHeldPending = true, true }
	if _, err := freesStart(t, root, []string{"main"}, nil, rollbacks); err != nil {
		t.Fatal(err)
	}
	stored := readIntent()
	f, err = freesStart(t, root, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if on, recount := freesOn(f, main); !on || !recount {
		t.Fatalf("restart without flags: frees %v recount %v, want both on", on, recount)
	}
	if !freesConf(f, main).GetCollectorPeerHeldPending() {
		t.Fatal("restart without flags dropped the peer-held rollback")
	}
	if on, _ := freesOn(f, other); on {
		t.Fatal("frees on for a Volume the intent does not name")
	}
	if !bytes.Equal(readIntent(), stored) {
		t.Fatal("restart without flags rewrote the intent")
	}
	if err := f.Check(le, root); err != nil {
		t.Fatal(err)
	}

	// A Volume of the same name in another directory keeps frees off, and
	// a bus in another root refuses the start.
	if on, _ := freesOn(f, filepath.Join(t.TempDir(), "main"+storage_native.VolumeExt)); on {
		t.Fatal("frees on for a Volume outside the intent's root")
	}
	if err := f.Check(le, t.TempDir()); err == nil {
		t.Fatal("bus root other than the intent's accepted")
	}

	// Refused starts leave the stored intent and its frees untouched.
	refused := []struct {
		name    string
		on, off []string
		set     func(*CollectorFrees)
	}{
		{name: "mistyped volume", on: []string{"mian"}},
		{name: "mistyped off", off: []string{"mian"}},
		{name: "path as volume", on: []string{"../main"}},
		{name: "on and off", on: []string{"other"}, off: []string{"other"}},
		{name: "rollback without a volume", set: func(f *CollectorFrees) { f.keepUnreferenced = true }},
		{name: "peer-held rollback without a volume", set: func(f *CollectorFrees) { f.peerHeldPending = true }},
		{name: "trust listed with a stored volume", set: func(f *CollectorFrees) { f.trustListed = true }},
	}
	for _, tc := range refused {
		if _, err := freesStart(t, root, tc.on, tc.off, tc.set); err == nil {
			t.Fatalf("%s: start accepted", tc.name)
		}
		if !bytes.Equal(readIntent(), stored) {
			t.Fatalf("%s: refused start changed the intent", tc.name)
		}
	}

	// Naming main again without the rollback clears it.
	f, err = freesStart(t, root, []string{"main"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if on, recount := freesOn(f, main); !on || recount || freesConf(f, main).GetCollectorPeerHeldPending() {
		t.Fatalf("renamed without rollback: frees %v recount %v peer-held pending %v", on, recount, freesConf(f, main).GetCollectorPeerHeldPending())
	}

	// An explicit off survives a restart without flags.
	if _, err := freesStart(t, root, nil, []string{"main"}, nil); err != nil {
		t.Fatal(err)
	}
	f, err = freesStart(t, root, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if on, _ := freesOn(f, main); on {
		t.Fatal("frees on after an explicit off and a restart")
	}

	// The online front proof survives a restart without flags, with or
	// without a Volume that frees, until an explicit off, which survives too.
	// A start that drops it keeps frees on and parks every dead block.
	t.Cleanup(func() { refscan.SetFrontProve(false) })
	if _, err := freesStart(t, root, []string{"main"}, nil, func(f *CollectorFrees) { f.verifyOnline = true }); err != nil {
		t.Fatal(err)
	}
	if !refscan.FrontProve() {
		t.Fatal("front proof off on the start that named it")
	}
	refscan.SetFrontProve(false)
	f, err = freesStart(t, root, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if on, _ := freesOn(f, main); !on || !refscan.FrontProve() {
		t.Fatalf("restart without flags: frees %v front proof %v, want both on", on, refscan.FrontProve())
	}
	stored = readIntent()
	if _, err := freesStart(t, root, nil, nil, func(f *CollectorFrees) { f.verifyOnline, f.verifyOnlineOff = true, true }); err == nil {
		t.Fatal("front proof on and off: start accepted")
	}
	if !bytes.Equal(readIntent(), stored) {
		t.Fatal("refused front proof flags changed the intent")
	}
	if _, err := freesStart(t, root, nil, []string{"main"}, nil); err != nil {
		t.Fatal(err)
	}
	if !refscan.FrontProve() {
		t.Fatal("turning frees off dropped the front proof")
	}
	if _, err := freesStart(t, root, nil, nil, func(f *CollectorFrees) { f.verifyOnlineOff = true }); err != nil {
		t.Fatal(err)
	}
	if _, err := freesStart(t, root, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if refscan.FrontProve() {
		t.Fatal("front proof on after an explicit off and a restart")
	}

	// A torn or hand-broken intent refuses the start instead of reading as
	// frees off.
	for _, data := range []string{
		`{"volume":[{"name":"main"`,
		`{"volume":[{"name":"b"},{"name":"a"}]}`,
		`{"volume":[{"name":"main"}]} {"volume":[]}`,
	} {
		if err := os.WriteFile(cli_frees.FilePath(root), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := freesStart(t, root, nil, nil, nil); err == nil {
			t.Fatalf("intent %s accepted", data)
		}
	}
}

// TestPluginImportKeepsAdoption exercises the import command's lazy bus open
// between two serve opens. Only serve may change the persisted frees switch.
func TestPluginImportKeepsAdoption(t *testing.T) {
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	path := filepath.Join(t.TempDir(), "account.s4wave")
	open := func(conf *volume_s4db.Config) *volume_s4db.Volume {
		t.Helper()
		v, err := volume_s4db.NewVolume(ctx, le, conf)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	closeVolume := func(v *volume_s4db.Volume) {
		t.Helper()
		if err := v.Close(); err != nil {
			t.Fatal(err)
		}
	}

	// Establish a completed adoption and remember the run across opens.
	serve := &volume_s4db.Config{Path: path, StoreConfig: &store_kvtx.Config{CollectorFrees: true}}
	v := open(serve)
	if _, err := v.Adopt(ctx); err != nil {
		t.Fatal(err)
	}
	before, _, err := v.ReadLiveness(ctx)
	if err != nil {
		t.Fatal(err)
	}
	closeVolume(v)

	// Stop at bus construction, before any actual manifest is needed.
	f := NewCollectorFrees()
	offline := &volume_s4db.Config{Path: path}
	cmd := buildPluginImportManifestCommand(func() cli_entrypoint.CliBus {
		f.ConfigureVolume("account", offline)
		return nil
	}, f)
	if err := cmd.Action(&cli.Context{Context: ctx}); err == nil {
		t.Fatal("expected missing bus")
	}
	if !offline.GetVolumeConfig().GCDisabled() || offline.GetStoreConfig().GetCollectorFrees() {
		t.Fatal("import must not schedule collection or enable frees")
	}

	// Both the import and the following serve must see the same completed run.
	for _, conf := range []*volume_s4db.Config{offline, serve} {
		v = open(conf)
		got, _, err := v.ReadLiveness(ctx)
		closeVolume(v)
		if err != nil {
			t.Fatal(err)
		}
		if !got.GetFrees() || got.GetAdoption() != block_gc.Adoption_ADOPTION_ADOPTED || got.GetAdoptionRun() != before.GetAdoptionRun() {
			t.Fatalf("lost adoption across open: frees=%v adoption=%v run=%q", got.GetFrees(), got.GetAdoption(), got.GetAdoptionRun())
		}
	}
}
