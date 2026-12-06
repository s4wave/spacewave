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
