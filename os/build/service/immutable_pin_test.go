package os_build_service_test

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/s4wave/spacewave/db/block"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// seedHostVolumeBuildObject initializes an in-memory FSHostVolume World object
// without reading any host path and returns its root BlockRef pin.
func seedHostVolumeBuildObject(t *testing.T, h *serviceHarness, objKey string) string {
	t.Helper()
	// Create an FSHostVolume World object in the parent Space engine and stamp its type.
	parentEngine := h.parentSpace.GetWorldEngine()
	if err := world.ExecTransaction(h.ctx, parentEngine, true, func(txCtx context.Context, ws world.WorldState) error {
		obj, _, err := world.CreateWorldObject(txCtx, ws, objKey, func(bcs *block.Cursor) error {
			bcs.SetBlock(unixfs_block.NewFSHostVolume("fixture-host-vol-id"), true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		return world_types.SetObjectType(txCtx, ws, objKey, unixfs_block.FSHostVolumeTypeID)
	}); err != nil {
		t.Fatalf("seed host volume %s: %v", objKey, err)
	}

	// Read back its root BlockRef to prove rejection even when the pin matches.
	parentWS := world.NewEngineWorldState(parentEngine, false)
	obj, exists, err := parentWS.GetObject(h.ctx, objKey)
	defer world.ReleaseObjectState(obj)
	if err != nil || !exists || obj == nil {
		t.Fatalf("lookup host volume %s: exists=%v err=%v", objKey, exists, err)
	}
	rootRef, _, err := obj.GetRootRef(h.ctx)
	if err != nil {
		t.Fatalf("get host volume root ref %s: %v", objKey, err)
	}
	return rootRef.GetRootRef().MarshalString()
}

// TestPlanBuildRejectsHostVolumeAndMalformedPins verifies that os/build/service
// rejects live FSHostVolume objects and syntactically malformed pins across
// Buildroot source, offline downloads, and package_trees inputs while accepting
// content-addressed UnixFS FSNode trees.
func TestPlanBuildRejectsHostVolumeAndMalformedPins(t *testing.T) {
	// Boot the real Spacewave build service harness with valid FSNode trees and a live FSHostVolume.
	h := newServiceHarness(t, nil, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot-imm", sampleSourceFS("imm-br-v1"))
	dlRef := h.seedUnixFSObject("os/downloads/imm-dl", fstest.MapFS{
		"busybox.tar.bz2": &fstest.MapFile{Data: []byte("archive-imm"), Mode: 0o644},
	})
	pkgRef := h.seedUnixFSObject("os/pkgs/imm-pkg", fstest.MapFS{
		"Makefile": &fstest.MapFile{Data: []byte("all:\n\t@true\n"), Mode: 0o644},
	})
	hostVolKey := "os/sources/live-host-vol"
	hostVolPin := seedHostVolumeBuildObject(t, h, hostVolKey)
	h.seedDevice("device/builder-imm", h.approvedTestDevice("worker/builder-imm"))

	// Define invalid workspace cases covering FSHostVolume and malformed pins.
	cases := []struct {
		name    string
		ws      *os_workspace.SkiffOSWorkspace
		wantSub string
	}{
		{
			name: "host volume as buildroot source",
			ws: &os_workspace.SkiffOSWorkspace{
				Name:                  "HostVol Buildroot",
				Board:                 "intel/x64",
				BuildrootSourceKey:    hostVolKey,
				BuildrootRevision:     hostVolPin,
				DraftRevision:         1,
				BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			},
			wantSub: "unsupported type",
		},
		{
			name: "host volume as downloads source",
			ws: &os_workspace.SkiffOSWorkspace{
				Name:                  "HostVol Downloads",
				Board:                 "intel/x64",
				BuildrootSourceKey:    "os/sources/buildroot-imm",
				BuildrootRevision:     brRef,
				DownloadsSourceKey:    hostVolKey,
				DownloadsRevision:     hostVolPin,
				DraftRevision:         1,
				BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			},
			wantSub: "non-unixfs",
		},
		{
			name: "host volume as package_trees input",
			ws: &os_workspace.SkiffOSWorkspace{
				Name:                  "HostVol PackageTree",
				Board:                 "intel/x64",
				BuildrootSourceKey:    "os/sources/buildroot-imm",
				BuildrootRevision:     brRef,
				PackageTrees:          []string{hostVolKey + "@" + hostVolPin},
				DraftRevision:         1,
				BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			},
			wantSub: "non-unixfs",
		},
		{
			name: "malformed buildroot pin",
			ws: &os_workspace.SkiffOSWorkspace{
				Name:                  "Malformed Buildroot Pin",
				Board:                 "intel/x64",
				BuildrootSourceKey:    "os/sources/buildroot-imm",
				BuildrootRevision:     "not-a-valid-blockref",
				DraftRevision:         1,
				BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			},
			wantSub: "malformed UnixFS pin",
		},
		{
			name: "malformed downloads pin",
			ws: &os_workspace.SkiffOSWorkspace{
				Name:                  "Malformed Downloads Pin",
				Board:                 "intel/x64",
				BuildrootSourceKey:    "os/sources/buildroot-imm",
				BuildrootRevision:     brRef,
				DownloadsSourceKey:    "os/downloads/imm-dl",
				DownloadsRevision:     "bad/pin",
				DraftRevision:         1,
				BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			},
			wantSub: "malformed UnixFS pin",
		},
		{
			name: "malformed package_trees pin",
			ws: &os_workspace.SkiffOSWorkspace{
				Name:                  "Malformed PackageTree Pin",
				Board:                 "intel/x64",
				BuildrootSourceKey:    "os/sources/buildroot-imm",
				BuildrootRevision:     brRef,
				PackageTrees:          []string{"os/pkgs/imm-pkg@not-a-valid-ref"},
				DraftRevision:         1,
				BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			},
			wantSub: "malformed UnixFS pin",
		},
	}

	// Confirm every invalid case fails closed with ErrSourcePinMismatch and the expected reason.
	for i, tc := range cases {
		wsKey := "os/workspace/imm-neg-" + string(rune('a'+i))
		h.seedWorkspace(wsKey, tc.ws)
		_, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey:              wsKey,
			ExpectedWorkspaceRevision: 1,
			Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:                 "device/builder-imm",
			RequiredOutputs:           []string{"bzImage"},
		})
		if err == nil || !strings.Contains(err.Error(), os_build_service.ErrSourcePinMismatch.Error()) || !strings.Contains(err.Error(), tc.wantSub) {
			t.Fatalf("%s: expected ErrSourcePinMismatch containing %q, got %v", tc.name, tc.wantSub, err)
		}
	}

	// Positive control: content-addressed FSNode buildroot, downloads, and package_trees succeed.
	const okKey = "os/workspace/imm-ok"
	h.seedWorkspace(okKey, &os_workspace.SkiffOSWorkspace{
		Name:                  "Valid FSNode",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot-imm",
		BuildrootRevision:     brRef,
		DownloadsSourceKey:    "os/downloads/imm-dl",
		DownloadsRevision:     dlRef,
		PackageTrees:          []string{"os/pkgs/imm-pkg@" + pkgRef},
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	resp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              okKey,
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-imm",
		RequiredOutputs:           []string{"bzImage"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(valid FSNode): %v", err)
	}
	if resp.GetSnapshot().GetRunId() == "" {
		t.Fatal("expected non-empty run_id for valid content-addressed FSNode plan")
	}
}
