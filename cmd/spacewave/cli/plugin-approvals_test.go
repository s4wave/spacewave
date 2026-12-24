//go:build !js

package spacewave_cli

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/net/hash"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

// TestApproveAllPendingIncludesPinnedBuild checks that --all-pending approves a
// pinned build that has no selected or running manifest, only its wait, once
// for each distinct root, and leaves a root that waits on another peer alone.
func TestApproveAllPendingIncludesPinnedBuild(t *testing.T) {
	// Describe a pinned plugin of this peer and one of another peer.
	waiting := func(pluginID, peerID string) (*s4wave_space.SpacePluginStatus, string) {
		// Derive a distinct manifest root from the plugin ID.
		h, err := hash.Sum(hash.HashType_HashType_SHA256, []byte(pluginID))
		if err != nil {
			t.Fatal(err)
		}
		ref := &bucket.ObjectRef{BucketId: "plugin", RootRef: &block.BlockRef{Hash: h}}
		return &s4wave_space.SpacePluginStatus{
			PluginId: pluginID,
			State:    s4wave_space.SpacePluginLifecycleState_SpacePluginLifecycleState_LOADING,
			Swap: &bldr_plugin.PluginSwap{State: &bldr_plugin.PluginSwap_AwaitingApproval{AwaitingApproval: &bldr_plugin.PluginSwapAwaitingApproval{
				CandidateManifestRef: ref.MarshalB58(), CandidateManifestRev: 6, PeerId: peerID,
			}}},
		}, h.MarshalString()
	}
	mine, root := waiting("colors", "peer-a")
	other, _ := waiting("shapes", "peer-b")

	// Two Spaces pin the same build.
	var pending []*pluginApprovalRow
	for _, space := range []string{"first", "second"} {
		rows, err := pendingApprovalRows(space, []*s4wave_space.SpacePluginStatus{mine, other})
		if err != nil {
			t.Fatal(err)
		}
		pending = append(pending, rows...)
	}

	// Only this peer's root is approved, once.
	var approved []string
	if err := approvePendingRows(t.Output(), pending, "peer-a", func(row *pluginApprovalRow) error {
		approved = append(approved, row.pluginID+" "+row.manifestRoot)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"colors " + root}; !slices.Equal(approved, want) {
		t.Fatalf("approved = %v, want %v", approved, want)
	}
}

// TestPluginApprovalWarning checks that the person reads what a plugin's viewers
// can do when they list a waiting root and before an approval is recorded.
func TestPluginApprovalWarning(t *testing.T) {
	// The warning states the access in plain words.
	const access = "viewers run inside the app with your full access to it"
	waiting := &pluginApprovalRow{pluginID: "colors", manifestRoot: "root", pending: true, peerID: "peer-a"}

	// Approving writes the warning once, before the first approval.
	var warn bytes.Buffer
	approved := 0
	second := &pluginApprovalRow{pluginID: "shapes", manifestRoot: "root", pending: true, peerID: "peer-a"}
	if err := approvePendingRows(&warn, []*pluginApprovalRow{waiting, second}, "peer-a", func(*pluginApprovalRow) error {
		approved++
		if strings.Count(warn.String(), access) != 1 {
			t.Errorf("warning before approval %d = %q", approved, warn.String())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if approved != 2 {
		t.Fatalf("approved %d roots, want 2", approved)
	}

	// Listing a waiting root writes the warning apart from the rows.
	var out bytes.Buffer
	warn.Reset()
	if err := writeApprovalRows(&out, &warn, []*pluginApprovalRow{waiting}, time.UTC); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(warn.String(), access) || strings.Contains(out.String(), access) {
		t.Fatalf("list wrote %q and warned %q", out.String(), warn.String())
	}

	// Listing only decided roots needs no warning.
	warn.Reset()
	if err := writeApprovalRows(&out, &warn, []*pluginApprovalRow{{pluginID: "colors", manifestRoot: "root"}}, time.UTC); err != nil {
		t.Fatal(err)
	}
	if warn.Len() != 0 {
		t.Fatalf("warned %q with nothing waiting", warn.String())
	}

	// The help of the approve command states it too.
	if !strings.Contains(newPluginApprovalsApproveCommand().Description, access) {
		t.Fatal("approve help does not state the access")
	}
}
