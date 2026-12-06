//go:build !js

package spacewave_cli

import (
	"bytes"
	"crypto/rand"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aperturerobotics/cli"
	"github.com/s4wave/spacewave/core/sobject"
	sobject_pack "github.com/s4wave/spacewave/core/sobject/pack"
	"github.com/s4wave/spacewave/db/block"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
)

// TestPackExportImportCLI exercises `spacewave pack export` and `spacewave pack
// import` across two air-gapped store directories.
func TestPackExportImportCLI(t *testing.T) {
	ctx := t.Context()
	soID := "space-cli-pack"
	dirA := t.TempDir()
	dirB := t.TempDir()
	packPath := filepath.Join(t.TempDir(), "transfer.swpack")

	// Seed two air-gapped stores with the same genesis Space.
	privA, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	peerA, err := peer.IDFromPrivateKey(privA)
	if err != nil {
		t.Fatal(err)
	}
	sfs := block_transform.NewStepFactorySet()
	sfs.AddStepFactory(transform_blockenc.NewStepFactory())
	genesis, change, err := sobject.BuildGenesisSOState(nil, sfs, soID, privA, []byte("cli-genesis"))
	if err != nil {
		t.Fatal(err)
	}
	storeA, err := sobject_pack.OpenFilePackStore(ctx, dirA, soID, peerA)
	if err != nil {
		t.Fatal(err)
	}
	storeB, err := sobject_pack.OpenFilePackStore(ctx, dirB, soID, peerA)
	if err != nil {
		t.Fatal(err)
	}
	if err := storeA.SeedState(genesis, change); err != nil {
		t.Fatal(err)
	}
	if err := storeB.SeedState(genesis.Clone(), change); err != nil {
		t.Fatal(err)
	}

	// Stage an encrypted block on storeA.
	payload := []byte("cli-sneakernet-block")
	h, err := hash.Sum(hash.HashType_HashType_SHA256, payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := storeA.StageBlock(ctx, block.NewBlockRef(h), &block.StoredBlock{Data: payload}); err != nil {
		t.Fatal(err)
	}

	// Run `spacewave pack export`.
	var out bytes.Buffer
	app := &cli.App{Writer: &out, Commands: []*cli.Command{newPackCommand()}}
	if err := app.RunContext(ctx, []string{"spacewave", "pack", "export", "--space", soID, "--store", dirA, "--out", packPath}); err != nil {
		t.Fatalf("pack export: %v", err)
	}
	if !strings.Contains(out.String(), "blocks=1") {
		t.Fatalf("unexpected export output: %s", out.String())
	}

	// Run `spacewave pack import` into storeB.
	out.Reset()
	if err := app.RunContext(ctx, []string{"spacewave", "pack", "import", "--space", soID, "--store", dirB, "--peer", peerA.String(), "--in", packPath}); err != nil {
		t.Fatalf("pack import: %v", err)
	}
	if !strings.Contains(out.String(), "blocks=1") {
		t.Fatalf("unexpected import output: %s", out.String())
	}
	if !storeB.HasBlock(h) {
		t.Fatal("expected imported block in storeB")
	}
}

// TestPackInitStageStatusCLI exercises the full standalone CLI lifecycle:
// `pack init --copy-genesis-to`, `pack stage`, `pack status`, `pack export`,
// `pack import`, and incremental `--since blocks:<key>` export.
func TestPackInitStageStatusCLI(t *testing.T) {
	ctx := t.Context()
	soID := "space-cli-lifecycle"
	dirA := t.TempDir()
	dirB := t.TempDir()
	packFull := filepath.Join(t.TempDir(), "full.swpack")
	packInc := filepath.Join(t.TempDir(), "inc.swpack")

	// Initialize genesis in dirA and seed dirB with the same trusted genesis.
	var out bytes.Buffer
	app := &cli.App{Writer: &out, Commands: []*cli.Command{newPackCommand()}}
	if err := app.RunContext(ctx, []string{"spacewave", "pack", "init", "--space", soID, "--store", dirA, "--copy-genesis-to", dirB}); err != nil {
		t.Fatalf("pack init: %v", err)
	}
	if !strings.Contains(out.String(), "initialized Space "+soID) {
		t.Fatalf("unexpected init output: %s", out.String())
	}

	// Stage one block in dirA, export to packFull, and import into dirB.
	out.Reset()
	if err := app.RunContext(ctx, []string{"spacewave", "pack", "stage", "--space", soID, "--store", dirA, "--text", "hello-sneakernet"}); err != nil {
		t.Fatalf("pack stage: %v", err)
	}
	out.Reset()
	if err := app.RunContext(ctx, []string{"spacewave", "pack", "export", "--space", soID, "--store", dirA, "--out", packFull}); err != nil {
		t.Fatalf("pack export: %v", err)
	}
	if !strings.Contains(out.String(), "blocks=1") {
		t.Fatalf("unexpected export output: %s", out.String())
	}
	out.Reset()
	if err := app.RunContext(ctx, []string{"spacewave", "pack", "import", "--space", soID, "--store", dirB, "--in", packFull}); err != nil {
		t.Fatalf("pack import: %v", err)
	}
	if !strings.Contains(out.String(), "blocks=1") {
		t.Fatalf("unexpected import output: %s", out.String())
	}

	// Check status on dirB and use its reported blocks:<key> frontier for an incremental export.
	out.Reset()
	if err := app.RunContext(ctx, []string{"spacewave", "pack", "status", "--space", soID, "--store", dirB}); err != nil {
		t.Fatalf("pack status: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) < 2 || !strings.HasPrefix(lines[1], "blocks:") {
		t.Fatalf("expected blocks:<key> line in status output: %s", out.String())
	}
	frontier := lines[1]

	// Incremental export with dirB's frontier should emit 0 blocks.
	out.Reset()
	if err := app.RunContext(ctx, []string{"spacewave", "pack", "export", "--space", soID, "--store", dirA, "--since", frontier, "--out", packInc}); err != nil {
		t.Fatalf("incremental pack export: %v", err)
	}
	if !strings.Contains(out.String(), "blocks=0") {
		t.Fatalf("expected 0 blocks in incremental export: %s", out.String())
	}

	// Verify `pack inspect`, 1-arg `pack import <file.swpack>` (auto-reading Space ID),
	// and `--since-pack <prev.swpack>` sugar.
	out.Reset()
	if err := app.RunContext(ctx, []string{"spacewave", "pack", "inspect", packFull}); err != nil {
		t.Fatalf("pack inspect: %v", err)
	}
	if !strings.Contains(out.String(), "space="+soID) || !strings.Contains(out.String(), "blocks=1") {
		t.Fatalf("unexpected inspect output: %s", out.String())
	}
	out.Reset()
	if err := app.RunContext(ctx, []string{"spacewave", "pack", "import", "--store", dirB, packFull}); err != nil {
		t.Fatalf("1-arg pack import: %v", err)
	}
	if !strings.Contains(out.String(), "imported Space "+soID) {
		t.Fatalf("unexpected 1-arg import output: %s", out.String())
	}
	packSincePack := filepath.Join(t.TempDir(), "since-pack.swpack")
	out.Reset()
	if err := app.RunContext(ctx, []string{"spacewave", "pack", "export", "--store", dirA, "--since-pack", packFull, soID, packSincePack}); err != nil {
		t.Fatalf("--since-pack export: %v", err)
	}
	if !strings.Contains(out.String(), "blocks=0") {
		t.Fatalf("expected 0 blocks with --since-pack: %s", out.String())
	}
}
