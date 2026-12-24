package resource_git_test

import (
	"context"
	"strings"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
	git_testbed "github.com/s4wave/spacewave/sdk/git/testbed"
	s4wave_git_world "github.com/s4wave/spacewave/sdk/git/world"
)

// rpcClient calls the Git RPCs of one worktree.
type rpcClient struct {
	*s4wave_git_world.WorktreeRPC
}

// ExecCall executes one RPC.
func (c rpcClient) ExecCall(ctx context.Context, service, method string, in, out srpc.Message) error {
	payload, err := in.MarshalVT()
	if err != nil {
		return err
	}
	resp, err := c.Call(ctx, service, method, payload)
	if err != nil {
		return err
	}
	return out.UnmarshalVT(resp)
}

// NewStream refuses a streaming RPC.
func (c rpcClient) NewStream(context.Context, string, string, srpc.Message) (srpc.Stream, error) {
	return nil, srpc.ErrUnimplemented
}

// newServices returns the services of a worktree holding files.
func newServices(t *testing.T, files map[string]string) (*git_testbed.Testbed, s4wave_git.SRPCGitWorktreeResourceServiceClient, s4wave_git.SRPCGitRepoResourceServiceClient) {
	t.Helper()
	tb := git_testbed.New(t, files)
	client := rpcClient{s4wave_git_world.NewWorktreeRPC(tb.Logger, tb.Bus, tb.Engine, tb.WS, git_testbed.WorktreeKey)}
	return tb, s4wave_git.NewSRPCGitWorktreeResourceServiceClient(client), s4wave_git.NewSRPCGitRepoResourceServiceClient(client)
}

// stagedPaths returns the paths that differ between HEAD and the index.
func stagedPaths(t *testing.T, worktree s4wave_git.SRPCGitWorktreeResourceServiceClient) string {
	t.Helper()
	resp, err := worktree.ListStagedChanges(t.Context(), &s4wave_git.ListStagedChangesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, change := range resp.GetChanges() {
		paths = append(paths, change.GetPath())
	}
	return strings.Join(paths, " ")
}

// TestCheckoutDryRun checks that a dry run answers like the checkout and changes
// neither the branches nor the worktree.
func TestCheckoutDryRun(t *testing.T) {
	// Ask to create a branch.
	tb, worktree, repo := newServices(t, map[string]string{"a.txt": "a\n"})
	ctx, head := t.Context(), tb.Head.String()
	req := &s4wave_git.CheckoutRequest{
		Target:         &s4wave_git.CheckoutRequest_Branch{Branch: "next"},
		CreateBranchAt: head,
		ExpectedHead:   head,
		DryRun:         true,
	}
	resp, err := worktree.Checkout(ctx, req)
	if err != nil || resp.GetHeadCommitHash() != head {
		t.Fatalf("dry run returned %v, %v", resp, err)
	}

	// Nothing changed.
	refs, err := repo.ListRefs(ctx, &s4wave_git.ListRefsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(refs.GetBranches()) != 1 {
		t.Fatalf("the dry run created a branch: %v", refs.GetBranches())
	}
	info, err := worktree.GetWorktreeInfo(ctx, &s4wave_git.GetWorktreeInfoRequest{})
	if err != nil || info.GetHeadRef() != "refs/heads/"+git_testbed.Branch {
		t.Fatalf("the dry run moved HEAD: %v, %v", info, err)
	}

	// The same request without the dry run changes both, once.
	req.DryRun = false
	if _, err := worktree.Checkout(ctx, req); err != nil {
		t.Fatal(err)
	}
	if _, err := worktree.Checkout(ctx, req); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("creating the branch again returned %v", err)
	}
	req.CreateBranchAt, req.ExpectedHead = "", strings.Repeat("1", 40)
	if _, err := worktree.Checkout(ctx, req); err == nil || !strings.Contains(err.Error(), "HEAD moved") {
		t.Fatalf("a checkout from another HEAD returned %v", err)
	}
}

// TestStageContent stages content without a workdir and checks each way a name
// can change between a file and a directory.
func TestStageContent(t *testing.T) {
	// Replace a file with a directory and a directory with a file.
	_, worktree, _ := newServices(t, map[string]string{"dir/a": "a\n", "dir/b": "b\n", "file": "file\n"})
	ctx := t.Context()
	stage := func(removed []string, names ...string) error {
		req := &s4wave_git.StageFilesRequest{RemovedPaths: removed}
		for _, name := range names {
			req.Files = append(req.Files, &s4wave_git.StageFile{Path: name, Mode: 0o100644, Content: []byte(name)})
		}
		_, err := worktree.StageFiles(ctx, req)
		return err
	}
	if err := stage(nil, "dir", "file/inner"); err != nil {
		t.Fatal(err)
	}
	if got := stagedPaths(t, worktree); got != "dir dir/a dir/b file file/inner" {
		t.Fatalf("staged %q", got)
	}

	// Unstaging the two names also unstages what changed beneath them.
	if _, err := worktree.UnstageFiles(ctx, &s4wave_git.UnstageFilesRequest{Paths: []string{"dir", "file"}}); err != nil {
		t.Fatal(err)
	}
	if got := stagedPaths(t, worktree); got != "" {
		t.Fatalf("still staged %q", got)
	}

	// Refuse paths that leave the worktree or enter .git, and name nothing twice.
	for _, name := range []string{"../x", "/x", "a//b", ".git/config", "sub/.GIT/hooks/x", ""} {
		if err := stage(nil, name); err == nil {
			t.Fatalf("staged %q", name)
		}
	}
	if err := stage(nil, "x", "x/y"); err == nil {
		t.Fatal("staged one name as a file and as a directory")
	}
	if err := stage([]string{"missing", "file"}); err != nil {
		t.Fatal(err)
	}
	if got := stagedPaths(t, worktree); got != "file" {
		t.Fatalf("staged %q", got)
	}
}

// TestReadBlobsPaging reads more content than one response holds.
func TestReadBlobsPaging(t *testing.T) {
	// Commit a blob of 5 MiB beside a small one.
	large := strings.Repeat("0123456789abcdef", 5<<20/16)
	_, worktree, repo := newServices(t, map[string]string{"large": large, "small": "small"})
	entries, err := worktree.ListIndexEntries(t.Context(), &s4wave_git.ListIndexEntriesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	hashes := []string{entries.GetEntries()[0].GetHash(), entries.GetEntries()[1].GetHash()}

	// The first response ends inside the large blob.
	first, err := repo.ReadBlobs(t.Context(), &s4wave_git.ReadBlobsRequest{Hashes: hashes})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.GetBlobs()) != 1 || first.GetBlobs()[0].GetSize() != uint64(len(large)) || len(first.GetBlobs()[0].GetData()) >= len(large) {
		t.Fatalf("the first response holds %d blobs", len(first.GetBlobs()))
	}

	// The second continues there and reaches the small blob.
	offset := len(first.GetBlobs()[0].GetData())
	second, err := repo.ReadBlobs(t.Context(), &s4wave_git.ReadBlobsRequest{Hashes: hashes, Offset: uint64(offset)})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.GetBlobs()) != 2 || large[:offset]+string(second.GetBlobs()[0].GetData()) != large || string(second.GetBlobs()[1].GetData()) != "small" {
		t.Fatal("the second response does not continue the first")
	}
}
