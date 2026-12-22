//go:build !js

package devtool

import (
	"path/filepath"
	"testing"

	devtool_store "github.com/s4wave/spacewave/bldr/devtool/store"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_project_controller "github.com/s4wave/spacewave/bldr/project/controller"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	"github.com/sirupsen/logrus"
)

// TestExportChangedHoldsOnlyBuiltPlatforms checks that an export holds the
// platforms this build compiled and leaves out a platform an earlier build left
// in the World, and that a built platform the World lacks fails the export.
func TestExportChangedHoldsOnlyBuiltPlatforms(t *testing.T) {
	// Open the devtool volume.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	vol, err := devtool_store.OpenVolumeFile(ctx, le, filepath.Join(t.TempDir(), devtool_store.FileName), true)
	if err != nil {
		t.Fatal(err)
	}
	defer vol.Close()

	// Open the World a build writes into.
	eng, err := devtool_store.OpenWorld(ctx, le, vol, true)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	ws := world.NewEngineWorldState(eng, true)

	// Store an old js build beside newer native builds.
	stage, err := eng.StageWorldState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Release()
	for _, meta := range []*bldr_manifest.ManifestMeta{
		{ManifestId: "gizmo-core", BuildType: "production", PlatformId: "js", Rev: 354},
		{ManifestId: "gizmo-core", BuildType: "production", PlatformId: "desktop/darwin/arm64", Rev: 627},
		{ManifestId: "gizmo-core", BuildType: "production", PlatformId: "desktop/darwin/arm64", Rev: 628},
		{ManifestId: "gizmo-core", BuildType: "production", PlatformId: "desktop/linux/amd64", Rev: 628},
	} {
		// Write the manifest block into the World's bucket.
		var ref *bldr_manifest.ManifestRef
		err := stage.AccessWorldState(ctx, nil, func(bls *bucket_lookup.Cursor) error {
			// Write the block at a new root.
			btx, bcs := bls.BuildTransactionAtRef(nil, nil)
			bcs.SetBlock(bldr_manifest.NewManifest(meta, "entry"), true)
			root, _, err := btx.Write(ctx, true)
			if err != nil {
				return err
			}

			// Name the block by the World's bucket and transform.
			objRef := bls.GetRef().Clone()
			objRef.RootRef = root
			ref = bldr_manifest.NewManifestRef(meta, objRef)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}

		// Link the manifest from the plugin host.
		key := bldr_manifest.NewManifestArtifactKey(ref.GetManifestRef())
		op := bldr_manifest_world.NewStoreManifestOp(key, []string{devtool_store.PluginHostObjectKey}, ref)
		if _, _, err := ws.ApplyWorldOp(ctx, op, vol.GetPeerID()); err != nil {
			t.Fatal(err)
		}
	}

	// Export the two native builds.
	d := &DevtoolBus{worldState: ws}
	dir := t.TempDir()
	built := []*bldr_project_controller.ManifestBuilderConfig{
		bldr_project_controller.NewManifestBuilderConfig("gizmo-core", "production", "desktop/darwin/arm64", "devtool"),
		bldr_project_controller.NewManifestBuilderConfig("gizmo-core", "production", "desktop/linux/amd64", "devtool"),
	}
	exported, err := d.exportChanged(ctx, le, dir, built, "")
	if err != nil {
		t.Fatal(err)
	}

	// The export holds each native platform at its latest rev and no js.
	got := make(map[string]uint64)
	exportVol, err := devtool_store.OpenVolumeCopy(ctx, le, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer exportVol.Close()
	refs, err := devtool_store.LookupManifestSet(ctx, le, exportVol, "gizmo-core")
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range refs {
		got[ref.GetMeta().GetPlatformId()] = ref.GetMeta().GetRev()
	}
	if len(got) != 2 || got["desktop/darwin/arm64"] != 628 || got["desktop/linux/amd64"] != 628 {
		t.Fatalf("exported platforms = %v, want both native platforms at rev 628", got)
	}

	// A build whose manifest never reached the World fails, keeping the roots
	// exported before it.
	built = append(built, bldr_project_controller.NewManifestBuilderConfig("gizmo-core", "production", "desktop/windows/amd64", "devtool"))
	if roots, err := d.exportChanged(ctx, le, dir, built, exported); err == nil || roots != exported {
		t.Fatalf("export without a built platform = %q, %v; want the earlier roots and an error", roots, err)
	}
}
