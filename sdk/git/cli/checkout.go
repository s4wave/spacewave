//go:build !js

package git_cli

import (
	"context"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/pkg/errors"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

// checkoutOptions are the options of git checkout.
var checkoutOptions = options{
	"-b":            needsArg,
	"-f --force":    noArg,
	"-q --quiet":    noArg,
	"--detach":      noArg,
	"--no-track":    noArg,
	"--no-progress": noArg,
	"--no-guess":    noArg,
}

// switchOptions are the options of git switch.
var switchOptions = options{
	"-c --create":                  needsArg,
	"-f --discard-changes --force": noArg,
	"-q --quiet":                   noArg,
	"-d --detach":                  noArg,
	"--no-track":                   noArg,
	"--no-progress":                noArg,
	"--no-guess":                   noArg,
}

// switchRequest is a move of HEAD.
type switchRequest struct {
	// create is the branch to create, or empty.
	create string
	// target is the branch or revision to check out.
	target string
	// detach checks out the commit of a branch without the branch.
	detach bool
	// force discards the changes of tracked files.
	force bool
	// quiet prints nothing.
	quiet bool
}

// checkout runs git checkout.
func (c *command) checkout(ctx context.Context) error {
	// Parse the arguments.
	args, err := checkoutOptions.parse(c.args)
	if err != nil {
		return c.orRefuse(err)
	}
	if err := c.connect(ctx); err != nil {
		return err
	}
	h, err := c.co.readHead(ctx)
	if err != nil {
		return err
	}

	// Restore files when paths are given, from the index or from a revision.
	create, creates := args.last("-b")
	if args.dashes && len(args.paths) != 0 {
		if creates || len(args.args) > 1 {
			return fatalf("git checkout: '-b' and several revisions cannot be used with paths")
		}
		return c.restoreFiles(ctx, h, strings.Join(args.args, ""), args.paths)
	}

	// Read the first argument as a branch or a revision before a path.
	req := &switchRequest{
		create: create, detach: args.has("--detach"), force: args.has("--force"), quiet: args.has("--quiet"),
	}
	if len(args.args) != 0 {
		req.target = args.args[0]
	}
	if !creates && len(args.args) != 0 {
		_, err := c.co.resolve(ctx, h, req.target)
		var exit *exitError
		switch {
		case errors.As(err, &exit) && c.isPath(req.target):
			return c.restoreFiles(ctx, h, "", args.args)
		case errors.As(err, &exit):
			return refusef("pathspec '%s' did not match any file(s) known to git", req.target)
		case err != nil:
			return c.orRefuse(err)
		case len(args.args) > 1:
			return c.restoreFiles(ctx, h, req.target, args.args[1:])
		}
	}
	if len(args.args) > 1 {
		return fatalf("'%s' is not a commit and a branch '%s' cannot be created from it", args.args[1], create)
	}
	return c.moveHead(ctx, h, req)
}

// switchBranch runs git switch.
func (c *command) switchBranch(ctx context.Context) error {
	// Parse the arguments.
	args, err := switchOptions.parse(c.args)
	if err != nil {
		return c.orRefuse(err)
	}
	create, creates := args.last("--create")
	if len(args.args) > 1 || len(args.args) == 0 && !creates {
		return fatalf("missing branch or commit argument")
	}
	if err := c.connect(ctx); err != nil {
		return err
	}
	h, err := c.co.readHead(ctx)
	if err != nil {
		return err
	}

	// Require a branch unless the caller asks to detach HEAD.
	req := &switchRequest{
		create: create, detach: args.has("--detach"), force: args.has("--force"), quiet: args.has("--quiet"),
	}
	if len(args.args) != 0 {
		req.target = args.args[0]
	}
	if !creates && !req.detach {
		exists, err := c.isBranch(ctx, req.target)
		if err != nil {
			return err
		}
		if !exists {
			return fatalf("invalid reference: %s", req.target)
		}
	}
	return c.moveHead(ctx, h, req)
}

// isBranch reports whether the repository has a branch.
func (c *command) isBranch(ctx context.Context, name string) (bool, error) {
	resp, err := c.co.repo.ResolveRef(ctx, &s4wave_git.ResolveRefRequest{RefName: "refs/heads/" + name})
	return err == nil && !resp.GetNotFound(), err
}

// moveHead checks out a branch or a commit.
//
// It asks the worktree whether it accepts the move, writes the files that
// differ, and then moves HEAD and the index. When it stops in between, the files
// show as changes and nothing is lost.
func (c *command) moveHead(ctx context.Context, h *head, req *switchRequest) error {
	// Find the commit and the branch to check out.
	out := &s4wave_git.CheckoutRequest{ExpectedHead: h.commit, Force: req.force}
	target := h.commit
	if req.target != "" {
		resp, err := c.co.resolve(ctx, h, req.target)
		if err != nil {
			return c.orRefuse(err)
		}
		target = resp.GetCommitHash()
	}
	branch := req.create
	if branch == "" && !req.detach {
		exists, err := c.isBranch(ctx, req.target)
		if err != nil {
			return err
		}
		if exists {
			branch = req.target
		}
	}
	if branch == "" && req.target == "" && !req.detach {
		branch = h.branch()
	}

	// Describe the move. A new branch without commits starts at HEAD.
	if branch == "" {
		out.Target = &s4wave_git.CheckoutRequest_Commit{Commit: target}
	} else {
		out.Target = &s4wave_git.CheckoutRequest_Branch{Branch: branch}
	}
	if req.create != "" {
		out.CreateBranchAt = target
		if target == "" {
			out.CreateBranchAt = "HEAD"
		}
	}

	// Find the files to write, and refuse to overwrite a changed one.
	out.DryRun = true
	if _, err := c.co.worktree.Checkout(ctx, out); err != nil {
		return refusef("%s", err.Error())
	}
	changes, err := c.checkoutChanges(ctx, h, target, req.force)
	if err != nil {
		return err
	}
	if !req.force {
		if err := c.checkOverwrite(ctx, changes); err != nil {
			return err
		}
	}

	// Write the files, then move HEAD.
	if err := c.writeTree(ctx, changes); err != nil {
		return err
	}
	out.DryRun = false
	if _, err := c.co.worktree.Checkout(ctx, out); err != nil {
		return refusef("HEAD did not move, but the files of '%s' are already written: %s", firstValue(branch, req.target), err.Error())
	}
	if !req.quiet {
		c.printMoved(h, req, branch, target)
	}

	// A failing hook cannot undo the checkout.
	if err := c.runHook(ctx, "post-checkout", hookHash(h.commit), hookHash(target), "1"); err != nil {
		c.errorln("warning: the post-checkout hook failed")
	}
	return nil
}

// hookHash returns the hash passed to a hook, which is zero without a commit.
func hookHash(commit string) string {
	if commit == "" {
		return strings.Repeat("0", 40)
	}
	return commit
}

// printMoved says what is checked out now.
func (c *command) printMoved(h *head, req *switchRequest, branch, target string) {
	switch {
	case req.create != "":
		c.errorln("Switched to a new branch '" + branch + "'")
	case branch != "" && branch == h.branch():
		c.errorln("Already on '" + branch + "'")
	case branch != "":
		c.errorln("Switched to branch '" + branch + "'")
	default:
		c.errorln("HEAD is now at " + shortHash(target))
	}
}

// checkoutChanges returns the changes that bring the files to a commit. A
// forced checkout includes every changed tracked file.
func (c *command) checkoutChanges(ctx context.Context, h *head, target string, force bool) ([]*s4wave_git.FileChange, error) {
	// Compare the commits.
	var changes []*s4wave_git.FileChange
	var err error
	if h.commit != target {
		changes, err = c.co.treeChanges(ctx, h.commit, target)
	}
	if err != nil || !force {
		return changes, err
	}

	// Bring the files that differ from the index back to it, those staged
	// differently back to the target, and the rest from one commit to the other.
	byPath := make(map[string]*s4wave_git.FileChange)
	scan, err := c.scan(ctx, scanOptions{})
	if err != nil {
		return nil, err
	}
	for _, change := range scan.changes {
		byPath[change.staged.GetPath()] = &s4wave_git.FileChange{
			Path: change.staged.GetPath(), NewHash: change.staged.GetHash(), NewMode: change.staged.GetMode(),
		}
	}
	staged, err := c.co.stagedChanges(ctx, "")
	if err != nil {
		return nil, err
	}
	for _, change := range staged {
		byPath[change.GetPath()] = &s4wave_git.FileChange{Path: change.GetPath(), NewHash: change.GetOldHash(), NewMode: change.GetOldMode()}
	}
	for _, change := range changes {
		byPath[change.GetPath()] = change
	}

	// Restore the files with a conflict too, whose version only the commit has.
	if len(scan.unmerged) != 0 {
		all, err := c.co.treeChanges(ctx, "", target)
		if err != nil {
			return nil, err
		}
		for _, name := range scan.unmerged {
			byPath[name] = &s4wave_git.FileChange{Path: name}
		}
		for _, change := range all {
			if _, ok := byPath[change.GetPath()]; ok {
				byPath[change.GetPath()] = change
			}
		}
	}
	return sortedChanges(byPath), nil
}

// sortedChanges returns the changes by path.
func sortedChanges(byPath map[string]*s4wave_git.FileChange) []*s4wave_git.FileChange {
	changes := make([]*s4wave_git.FileChange, 0, len(byPath))
	for _, change := range byPath {
		changes = append(changes, change)
	}
	slices.SortFunc(changes, func(a, b *s4wave_git.FileChange) int { return strings.Compare(a.GetPath(), b.GetPath()) })
	return changes
}

// checkOverwrite refuses changes that would overwrite a file that is neither
// the staged version nor already the new one.
func (c *command) checkOverwrite(ctx context.Context, changes []*s4wave_git.FileChange) error {
	// Read the staged version of each path. An index entry above or beneath a
	// path does not own the file there.
	root, err := os.OpenRoot(c.co.root)
	if err != nil {
		return err
	}
	defer root.Close()
	s := &scanner{c: c, root: root, realDirs: make(map[string]bool), fileMode: c.config.getBool("core.fileMode", true)}

	// Look up the entries.
	paths := make([]string, 0, len(changes))
	for _, change := range changes {
		paths = append(paths, change.GetPath())
	}
	entries, err := s.changedEntries(ctx, paths)
	if err != nil {
		return err
	}
	staged := make(map[string]*s4wave_git.IndexEntry, len(entries))
	for _, ent := range entries {
		staged[ent.GetPath()] = ent
	}

	// Compare each file. One that is missing has nothing to lose.
	var changed, untracked []string
	for _, change := range changes {
		// Find what is at the path, which can be a file at a parent directory.
		name := change.GetPath()
		ent := staged[name]
		file, blocked, err := s.fileInWay(name, staged)
		if err != nil {
			return err
		}
		if blocked != "" {
			untracked = append(untracked, blocked)
			continue
		}
		if file == nil || file.hash == change.GetNewHash() && s.sameMode(file.mode, change.GetNewMode()) {
			continue
		}

		// The staged version is still in the repository.
		switch {
		case ent == nil:
			untracked = append(untracked, name)
		case file.hash != ent.GetHash() || !s.sameMode(file.mode, ent.GetMode()):
			changed = append(changed, name)
		}
	}
	return overwriteError(changed, slices.Compact(untracked))
}

// sameMode reports whether two file modes are the same as far as the checkout
// can tell.
func (s *scanner) sameMode(a, b uint32) bool {
	return a == b || !s.fileMode && isRegular(a) && isRegular(b)
}

// fileInWay returns the file at a path. It also returns the path of an untracked
// file that a new file at that path would replace: one at a parent directory, or
// one in a directory at the path itself.
func (s *scanner) fileInWay(name string, staged map[string]*s4wave_git.IndexEntry) (*workFile, string, error) {
	// Look for a file in place of a parent directory.
	for dir := range parents(name) {
		info, err := s.root.Lstat(dir)
		if isMissing(err) {
			return nil, "", nil
		}
		if err != nil {
			return nil, "", err
		}
		if !info.IsDir() {
			if staged[dir] == nil {
				return nil, dir, nil
			}
			return nil, "", nil
		}
	}

	// Look for an untracked file in a directory at the path.
	info, err := s.root.Lstat(name)
	if err != nil || !info.IsDir() {
		file, err := readWorkFile(s.root, name)
		return file, "", err
	}
	blocked := ""
	err = fs.WalkDir(s.root.FS(), name, func(file string, ent fs.DirEntry, err error) error {
		if err != nil || ent.IsDir() || staged[file] != nil {
			return err
		}
		blocked = file
		return fs.SkipAll
	})
	return nil, blocked, err
}

// overwriteError returns the error Git prints for files that a checkout would
// overwrite, or nil without any.
func overwriteError(changed, untracked []string) error {
	// Each list has a title and an advice.
	var message strings.Builder
	list := func(title string, names []string, advice string) {
		if len(names) != 0 {
			message.WriteString("error: " + title + "\n\t" + strings.Join(names, "\n\t") + "\n" + advice + "\n")
		}
	}

	// Print the lists that are not empty.
	list("Your local changes to the following files would be overwritten by checkout:", changed,
		"Please commit your changes before you switch branches.")
	list("The following untracked working tree files would be overwritten by checkout:", untracked,
		"Please move or remove them before you switch branches.")
	if message.Len() == 0 {
		return nil
	}
	return &exitError{code: exitFailure, message: message.String() + "Aborting"}
}
