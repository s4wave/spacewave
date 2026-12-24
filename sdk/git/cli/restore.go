//go:build !js

package git_cli

import (
	"context"
	"slices"

	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

// restoreOptions are the options of git restore.
var restoreOptions = options{
	"-S --staged":   noArg,
	"-W --worktree": noArg,
	"-s --source":   needsArg,
	"-q --quiet":    noArg,
}

// resetOptions are the options of git reset.
var resetOptions = options{
	"-q --quiet": noArg,
	"--mixed":    noArg,
}

// restore runs git restore.
func (c *command) restore(ctx context.Context) error {
	// Parse the arguments.
	args, err := restoreOptions.parse(c.args)
	if err != nil {
		return c.orRefuse(err)
	}
	source, hasSource := args.last("--source")
	names := slices.Concat(args.args, args.paths)
	if len(names) == 0 {
		return fatalf("you must specify path(s) to restore")
	}
	if args.has("--staged") && hasSource {
		return refusef("git restore: --staged with --source is not supported in a Spacewave checkout")
	}
	if err := c.connect(ctx); err != nil {
		return err
	}

	// Restore the index from HEAD, then the files from the index.
	if args.has("--staged") {
		if err := c.unstage(ctx, names); err != nil || !args.has("--worktree") {
			return err
		}
	}
	h, err := c.co.readHead(ctx)
	if err != nil {
		return err
	}
	changes, err := c.restoreChanges(ctx, h, source, names)
	if err != nil {
		return err
	}
	return c.writeTree(ctx, changes)
}

// reset runs git reset for the index. Moving a branch is not supported.
func (c *command) reset(ctx context.Context) error {
	// Parse the arguments. The first can be HEAD.
	args, err := resetOptions.parse(c.args)
	if err != nil {
		return c.orRefuse(err)
	}
	names := slices.Concat(args.args, args.paths)
	if len(args.args) != 0 && (args.args[0] == "HEAD" || args.args[0] == "@") {
		names = names[1:]
	} else if len(args.args) != 0 && !c.isPath(args.args[0]) {
		return refusef("git reset: only HEAD is supported in a Spacewave checkout, not %s", args.args[0])
	}
	if err := c.connect(ctx); err != nil {
		return err
	}

	// Unstage the paths, or everything.
	if len(names) == 0 {
		names = []string{":/"}
	}
	return c.unstage(ctx, names)
}

// unstage returns the index entries at the paths to their version in HEAD.
func (c *command) unstage(ctx context.Context, names []string) error {
	// Find what is staged there.
	paths, err := c.parsePaths(names)
	if err != nil {
		return c.orRefuse(err)
	}
	staged, err := c.co.stagedChanges(ctx, "")
	if err != nil {
		return err
	}
	req := &s4wave_git.UnstageFilesRequest{}
	for _, change := range staged {
		if paths.matches(change.GetPath()) {
			req.Paths = append(req.Paths, change.GetPath())
		}
	}

	// Unstage it.
	if len(req.GetPaths()) == 0 {
		return nil
	}
	_, err = c.co.worktree.UnstageFiles(ctx, req)
	return err
}

// restoreFiles overwrites files with their version in the index. With a
// revision, it stages the version of that revision too, as git checkout does.
func (c *command) restoreFiles(ctx context.Context, h *head, rev string, names []string) error {
	// Write the files.
	changes, err := c.restoreChanges(ctx, h, rev, names)
	if err != nil {
		return err
	}
	if err := c.writeTree(ctx, changes); err != nil {
		return err
	}

	// Stage them.
	if rev == "" {
		return nil
	}
	stage := &stageChanges{}
	for _, change := range changes {
		stage.files = append(stage.files, change.GetPath())
	}
	return c.stage(ctx, stage)
}

// restoreChanges returns the changes that bring files back to a revision, or to
// the index without one. A file that the revision does not have is left alone.
func (c *command) restoreChanges(ctx context.Context, h *head, rev string, names []string) ([]*s4wave_git.FileChange, error) {
	// Find the files that differ from the index.
	paths, err := c.parsePaths(names)
	if err != nil {
		return nil, c.orRefuse(err)
	}
	scan, err := c.scan(ctx, scanOptions{paths: paths})
	if err != nil {
		return nil, err
	}

	// Without a revision, a file has to have one version in the index.
	if len(scan.unmerged) != 0 && rev == "" {
		return nil, refusef("path '%s' is unmerged", scan.unmerged[0])
	}
	if rev == "" {
		if err := c.checkKnown(ctx, paths, scan); err != nil {
			return nil, err
		}
	}

	// Bring each file back to its version in the index.
	byPath := make(map[string]*s4wave_git.FileChange)
	for _, change := range scan.changes {
		byPath[change.staged.GetPath()] = &s4wave_git.FileChange{
			Path: change.staged.GetPath(), NewHash: change.staged.GetHash(), NewMode: change.staged.GetMode(),
		}
	}
	if rev == "" {
		return sortedChanges(byPath), nil
	}

	// Add the files whose version in the index is not the one of the revision.
	resp, err := c.co.resolve(ctx, h, rev)
	if err != nil {
		return nil, c.orRefuse(err)
	}
	staged, err := c.co.stagedChanges(ctx, resp.GetCommitHash())
	if err != nil {
		return nil, err
	}
	for _, change := range staged {
		// Leave out a file that only the index has.
		if !paths.matches(change.GetPath()) {
			continue
		}
		if change.GetOldHash() == "" {
			delete(byPath, change.GetPath())
			continue
		}
		byPath[change.GetPath()] = &s4wave_git.FileChange{Path: change.GetPath(), NewHash: change.GetOldHash(), NewMode: change.GetOldMode()}
	}
	return sortedChanges(byPath), nil
}

// checkKnown refuses a path that selects no tracked file.
func (c *command) checkKnown(ctx context.Context, paths pathspec, scan *scanResult) error {
	for i := range paths {
		// A path that selects a changed file is fine.
		item := &paths[i]
		if item.path == "" || item.pattern != nil || scan.selects(item) {
			continue
		}

		// So is one that selects an unchanged file.
		entries, _, err := c.co.indexEntries(ctx, &s4wave_git.ListIndexEntriesRequest{Paths: []string{item.path}})
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			return refusef("pathspec '%s' did not match any file(s) known to git", item.arg)
		}
	}
	return nil
}
