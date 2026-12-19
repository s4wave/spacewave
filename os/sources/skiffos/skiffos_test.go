package os_sources_skiffos

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_sources_buildroot "github.com/s4wave/spacewave/os/sources/buildroot"
)

// shaHex returns the lowercase SHA-256 hex digest of b.
func shaHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// makeTar packs files into a deterministic tar archive.
func makeTar(t *testing.T, files map[string][]byte) []byte {
	// Write regular files deterministically.
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	ts := time.Unix(1700000000, 0).UTC()
	for name, data := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), ModTime: ts}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestSkiffOSLayerCompositionProvenanceAndStage verifies ordered bottom-to-top
// layer composition, shadowed override tracing, board layer enforcement, and
// Space UnixFS staging for SkiffOS.
func TestSkiffOSLayerCompositionProvenanceAndStage(t *testing.T) {
	// Compose base board layer and Spacewave OS override layer.
	ctx := t.Context()
	layers := []LayerSpec{
		{
			Name:         "intel/x64",
			Revision:     "88fedcca",
			IsBoardLayer: true,
			BootProtocol: os_sources.BootProtocolBIOSBzImage,
			BuildrootFragments: map[string][]byte{
				"buildroot/arch": []byte("BR2_x86_64=y\nBR2_TOOLCHAIN_USES_GLIBC=y\nBR2_PACKAGE_JQ=n\n"),
			},
			KernelFragments: map[string][]byte{
				"kernel/base": []byte("CONFIG_VIRTIO_BLK=y\nCONFIG_EXT4_FS=y\n# CONFIG_S4FS is not set\n"),
			},
		},
		{
			Name:     "spacewave/os",
			Revision: "88fedcca",
			BuildrootFragments: map[string][]byte{
				"buildroot/pkgs": []byte("BR2_PACKAGE_JQ=y\n"),
			},
			KernelFragments: map[string][]byte{
				"kernel/s4fs": []byte("CONFIG_S4FS=y\n"),
			},
		},
	}
	showInfo := []byte("{\"busybox\":{\"type\":\"target\",\"version\":\"1.38.0\",\"licenses\":\"GPL-2.0\",\"dependencies\":[]},\"linux\":{\"type\":\"target\",\"version\":\"7.3.4\",\"licenses\":\"GPL-2.0\",\"dependencies\":[]}}")
	profile := os_sources.DefaultQEMUX64Profile(os_sources.ProviderSkiffOS, os_sources.ProviderSkiffOS)

	// Resolve SkiffOS plan and verify provenance traces shadowed assignments.
	prov := NewProvider()
	plan, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel: os_sources.EntryLevelSpacewaveOS,
		Profile:    profile,
		OwnedOutputs: []os_sources.OutputRole{
			os_sources.OutputRoleBaseRoot,
			os_sources.OutputRoleKernel,
			os_sources.OutputRoleModules,
			os_sources.OutputRoleBootloader,
			os_sources.OutputRoleInitramfsInputs,
		},
		Config: &ResolveConfig{
			SkiffOSSnapshot: os_sources.RepoSnapshotPin{Name: "skiffos", Revision: "88fedcca"},
			Layers:          layers,
			Buildroot: os_sources_buildroot.ResolveConfig{
				BuildrootSnapshot: os_sources.RepoSnapshotPin{Name: "buildroot", Revision: "d5e940f5"},
				ToolchainPin:      "x86_64-buildroot-linux-gnu",
				KernelRelease:     "7.3.4-skiff",
				ShowInfoJSON:      showInfo,
				ShowInfoDigest:    shaHex(showInfo),
			},
		},
	})
	if err != nil {
		t.Fatalf("SkiffOS Resolve failed: %v", err)
	}
	foundS4FSProv := false
	for _, pr := range plan.Provenance {
		if pr.Key == "CONFIG_S4FS" && pr.WinningLayer == "spacewave/os" && len(pr.Shadowed) == 1 && pr.Shadowed[0].Layer == "intel/x64" {
			foundS4FSProv = true
		}
	}
	if !foundS4FSProv {
		t.Fatalf("expected CONFIG_S4FS override provenance from spacewave/os over intel/x64, got %+v", plan.Provenance)
	}

	// Stage all SkiffOS outputs into Space UnixFS and verify full handoff passes.
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	rootTar := makeTar(t, map[string][]byte{"workload": []byte("init")})
	kernTar := makeTar(t, map[string][]byte{"boot/bzImage": []byte("bzImage")})
	modTar := makeTar(t, map[string][]byte{"lib/modules/7.3.4-skiff/kernel/fs/s4fs.ko": []byte("mod")})
	bootTar := makeTar(t, map[string][]byte{"boot/extlinux.conf": []byte("DEFAULT spacewave\n")})
	initrdTar := makeTar(t, map[string][]byte{"initramfs.cpio": []byte("cpio")})

	// Run StagePlan and verify Spacewave OS AssembleHandoff succeeds.
	outs, err := prov.StagePlan(ctx, plan, &os_sources.StageContext{
		Engine:     tb.Engine,
		WorldState: tb.WorldState,
		Profile:    profile,
		Mode:       os_sources.StageModeFixtureOnly,
		Config: &StageConfig{
			Buildroot: os_sources_buildroot.StageConfig{
				RoleArchives: map[os_sources.OutputRole][]byte{
					os_sources.OutputRoleBaseRoot:        rootTar,
					os_sources.OutputRoleKernel:          kernTar,
					os_sources.OutputRoleModules:         modTar,
					os_sources.OutputRoleBootloader:      bootTar,
					os_sources.OutputRoleInitramfsInputs: initrdTar,
				},
				RoleArchiveDigests: map[os_sources.OutputRole]string{
					os_sources.OutputRoleBaseRoot:        shaHex(rootTar),
					os_sources.OutputRoleKernel:          shaHex(kernTar),
					os_sources.OutputRoleModules:         shaHex(modTar),
					os_sources.OutputRoleBootloader:      shaHex(bootTar),
					os_sources.OutputRoleInitramfsInputs: shaHex(initrdTar),
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("SkiffOS StagePlan failed: %v", err)
	}
	if _, err := os_sources.AssembleHandoff(profile, outs); err != nil {
		t.Fatalf("SkiffOS AssembleHandoff failed: %v", err)
	}

	// Fail closed when board adapter roles are requested without a board layer.
	noBoard := []LayerSpec{{Name: "spacewave/os", Revision: "88fedcca"}}
	if _, err := prov.Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      profile,
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBootloader},
		Config: &ResolveConfig{
			SkiffOSSnapshot: os_sources.RepoSnapshotPin{Name: "skiffos", Revision: "88fedcca"},
			Layers:          noBoard,
			Buildroot: os_sources_buildroot.ResolveConfig{
				BuildrootSnapshot: os_sources.RepoSnapshotPin{Name: "buildroot", Revision: "d5e940f5"},
				ToolchainPin:      "x86_64-buildroot-linux-gnu",
				ShowInfoJSON:      showInfo,
				ShowInfoDigest:    shaHex(showInfo),
			},
		},
	}); !errors.Is(err, os_sources.ErrMissingRequiredOutput) {
		t.Fatalf("missing board layer: got %v, want ErrMissingRequiredOutput", err)
	}
}
