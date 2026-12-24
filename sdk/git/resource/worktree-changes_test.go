package resource_git_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	git_world "github.com/s4wave/spacewave/db/git/world"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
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
	if err := stage(nil, "x", "x"); err == nil || !strings.Contains(err.Error(), "duplicate path") {
		t.Fatalf("staging one file twice returned %v", err)
	}
	if got := stagedPaths(t, worktree); got != "" {
		t.Fatalf("the refused requests staged %q", got)
	}
	if err := stage([]string{"missing", "file"}); err != nil {
		t.Fatal(err)
	}
	if got := stagedPaths(t, worktree); got != "file" {
		t.Fatalf("staged %q", got)
	}
}

// TestStageLargeFile checks the size limit of a staged file.
func TestStageLargeFile(t *testing.T) {
	// Stage content of the largest size and refuse one more byte.
	_, worktree, _ := newServices(t, map[string]string{"file": "file\n"})
	for _, size := range []int{s4wave_git.MaxStageFileBytes, s4wave_git.MaxStageFileBytes + 1} {
		_, err := worktree.StageFiles(t.Context(), &s4wave_git.StageFilesRequest{
			Files: []*s4wave_git.StageFile{{Path: "large", Mode: 0o100644, Content: make([]byte, size)}},
		})
		if refused := err != nil; refused != (size > s4wave_git.MaxStageFileBytes) {
			t.Fatalf("staging %d bytes returned %v", size, err)
		}
	}
}

// TestDeleteBranchInUse checks which branches DeleteBranch keeps.
func TestDeleteBranchInUse(t *testing.T) {
	// Add a worktree that has no HEAD of its own, so it is on the branch of the
	// repository.
	tb, worktree, repo := newServices(t, map[string]string{"file": "file\n"})
	ctx, sharedKey := t.Context(), git_testbed.RepoKey+"/shared"
	workdir := &unixfs_world.UnixfsRef{ObjectKey: sharedKey + "/workdir", FsType: unixfs_world.FSType_FSType_FS_NODE}
	err := git_world.CreateWorldObjectWorktree(ctx, tb.Logger, tb.WS, sharedKey, git_testbed.RepoKey, workdir, true, nil, tb.Volume.GetPeerID(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if head, err := git_world.ReadWorktreeHead(ctx, tb.WS, sharedKey); err != nil || head != nil {
		t.Fatalf("the worktree has its own HEAD: %v, %v", head, err)
	}

	// Move the other worktree away from that branch.
	head := tb.Head.String()
	_, err = worktree.Checkout(ctx, &s4wave_git.CheckoutRequest{
		Target: &s4wave_git.CheckoutRequest_Branch{Branch: "next"}, CreateBranchAt: head, ExpectedHead: head,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Keep the branches of both, and refuse a name that is not a branch.
	for name, want := range map[string]string{
		git_testbed.Branch: "checked out in worktree \"" + sharedKey + "\"",
		"next":             "checked out in worktree \"" + git_testbed.WorktreeKey + "\"",
		"":                 "invalid",
		"../../HEAD":       "invalid",
		"a..b":             "invalid",
	} {
		_, err := repo.DeleteBranch(ctx, &s4wave_git.DeleteBranchRequest{Name: name})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("deleting %q returned %v, want %q", name, err, want)
		}
	}
}

// TestCommitterTime checks that a committer without a time gets the time of the
// author.
func TestCommitterTime(t *testing.T) {
	// Commit with and without a committer time.
	tb, worktree, _ := newServices(t, map[string]string{"file": "file\n"})
	const authored = 1700000300
	for _, committed := range []int64{0, authored + 60} {
		resp, err := worktree.CommitFiles(t.Context(), &s4wave_git.CommitFilesRequest{
			Message: "empty", AuthorName: "Ada", AuthorEmail: "ada@example.com", AuthorTimestamp: authored, AllowEmpty: true,
			Committer: &s4wave_git.CommitSignature{Name: "Bob", Email: "bob@example.com", Timestamp: committed},
		})
		if err != nil {
			t.Fatal(err)
		}

		// Read the stored commit.
		want := max(committed, authored)
		_, _, err = git_world.AccessWorldObjectRepo(t.Context(), tb.WS, git_testbed.RepoKey, false, nil, nil, nil, func(repo *git.Repository) error {
			// Compare the committer with the request.
			commit, err := repo.CommitObject(plumbing.NewHash(resp.GetCommitHash()))
			if err != nil {
				return err
			}
			if commit.Committer.Name != "Bob" || commit.Committer.When.Unix() != want {
				t.Errorf("committer = %v, want the time %d", commit.Committer, want)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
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
