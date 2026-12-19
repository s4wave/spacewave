package os_build_test

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	os_build "github.com/s4wave/spacewave/os/build"
)

// TestPP8PromoteVerifiedOutputsDeterministicRoleAndPrimaryStepRouting proves
// that ChildSpace.PromoteVerifiedOutputs selects PrimaryOutputStep for board
// outputs and sources-handoff for role:* outputs deterministically instead of
// depending on Go map iteration order.
func TestPP8PromoteVerifiedOutputsDeterministicRoleAndPrimaryStepRouting(t *testing.T) {
	// Start an isolated parent/child testbed with explicit promote grants for both targets.
	h := newBuildHarness(t, harnessOptions{
		policy: &os_build.ChildSpacePolicy{
			ChildSpaceID:  "child-pp8-promote-det",
			ParentSpaceID: "parent-pp8-promote-det",
			ReadInputs:    map[string]struct{}{},
			PromoteTargets: map[string]struct{}{
				"os/artifacts/images":         {},
				"os/artifacts/role-base-root": {},
			},
		},
	})

	// Seed competing UnixFS trees in the child Space to expose any map-order nondeterminism.
	wrongImagesRef := seedChildMarkerTree(t, h, "os-build/test/wrong-images", "wrong-images")
	rightImagesRef := seedChildMarkerTree(t, h, "os-build/test/right-images", "primary-assemble-images")
	wrongRoleRef := seedChildMarkerTree(t, h, "os-build/test/wrong-role", "wrong-role")
	rightRoleRef := seedChildMarkerTree(t, h, "os-build/test/right-role", "verified-sources-handoff")

	// Construct a succeeded RunSnapshot where alphabetically earlier tasks also carry the same output names.
	snap := &os_build.RunSnapshot{
		RunID:             "run-pp8-det",
		JobKey:            "forge/job/pp8-det",
		ChildSpaceID:      h.child.Policy.ChildSpaceID,
		PrimaryOutputStep: "z-primary-assemble",
		Phase:             os_build.PhaseSucceeded,
		OutputsVerified:   true,
		Tasks: map[string]*os_build.TaskSnapshot{
			"aaa-early-step": {
				Name:     "aaa-early-step",
				State:    "complete",
				Complete: true,
				OutputRefs: map[string]*block.BlockRef{
					"images":         wrongImagesRef,
					"role:base_root": wrongRoleRef,
				},
			},
			"compile": {
				Name:     "compile",
				State:    "complete",
				Complete: true,
				OutputRefs: map[string]*block.BlockRef{
					"images":         wrongImagesRef,
					"role:base_root": wrongRoleRef,
				},
			},
			"z-primary-assemble": {
				Name:     "z-primary-assemble",
				State:    "complete",
				Complete: true,
				OutputRefs: map[string]*block.BlockRef{
					"images":         rightImagesRef,
					"role:base_root": wrongRoleRef,
				},
			},
			"sources-handoff": {
				Name:     "sources-handoff",
				State:    "complete",
				Complete: true,
				OutputRefs: map[string]*block.BlockRef{
					"role:base_root": rightRoleRef,
				},
			},
		},
	}

	// Repeat promotions across many iterations to prove deterministic PrimaryOutputStep and role:* selection.
	wantImagesSum := sha256HexString("primary-assemble-images")
	wantRoleSum := sha256HexString("verified-sources-handoff")
	ts := time.Unix(1700000500, 0).UTC()
	for i := range 20 {
		imgRef, err := h.child.PromoteVerifiedOutputs(h.ctx, h.parentTB.Engine, snap, "images", "os/artifacts/images", ts)
		if err != nil {
			t.Fatalf("iter %d PromoteVerifiedOutputs(images) failed: %v", i, err)
		}
		if got := promotedMarkerSHA256(t, h, imgRef); got != wantImagesSum {
			t.Fatalf("iter %d promoted wrong images tree: sha256=%s, want=%s", i, got, wantImagesSum)
		}

		roleRef, err := h.child.PromoteVerifiedOutputs(h.ctx, h.parentTB.Engine, snap, "role:base_root", "os/artifacts/role-base-root", ts)
		if err != nil {
			t.Fatalf("iter %d PromoteVerifiedOutputs(role:base_root) failed: %v", i, err)
		}
		if got := promotedMarkerSHA256(t, h, roleRef); got != wantRoleSum {
			t.Fatalf("iter %d promoted wrong role:base_root tree: sha256=%s, want=%s", i, got, wantRoleSum)
		}
	}
}

// seedChildMarkerTree writes marker.txt into h.child.Engine under objKey and returns its BlockRef.
func seedChildMarkerTree(t *testing.T, h *buildHarness, objKey, content string) *block.BlockRef {
	t.Helper()
	ref, err := os_build.StoreBytesMapAsUnixFS(
		h.ctx,
		h.child.Engine,
		objKey,
		map[string][]byte{"marker.txt": []byte(content)},
		time.Unix(1700000400, 0).UTC(),
	)
	if err != nil {
		t.Fatalf("StoreBytesMapAsUnixFS(%s): %v", objKey, err)
	}
	return ref
}

// promotedMarkerSHA256 returns the verified SHA-256 digest of marker.txt inside rootRef.
func promotedMarkerSHA256(t *testing.T, h *buildHarness, rootRef *block.BlockRef) string {
	// Inspect the promoted parent UnixFS tree and locate marker.txt.
	t.Helper()
	manifest, err := os_build.InspectUnixFSTree(h.ctx, h.parentTB.WorldState, "promoted", rootRef)
	if err != nil {
		t.Fatalf("InspectUnixFSTree(promoted): %v", err)
	}
	for _, e := range manifest.Entries {
		if e.Path == "marker.txt" {
			return e.SHA256
		}
	}
	t.Fatal("promoted tree missing marker.txt")
	return ""
}

// sha256HexString computes the lowercase hex SHA-256 digest of s.
func sha256HexString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
