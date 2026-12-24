//go:build !js

package git_cli

import (
	"context"
	"path"
	"slices"

	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

// branchOptions are the options of git branch.
var branchOptions = options{
	"--show-current": noArg,
	"-l --list":      noArg,
	"-d --delete":    noArg,
	"-D":             noArg,
	"-f --force":     noArg,
	"-q --quiet":     noArg,
	"--no-color":     noArg,
	"--no-column":    noArg,
	"--no-track":     noArg,
}

// branch runs git branch.
func (c *command) branch(ctx context.Context) error {
	// Parse the arguments. An option that is not known can belong to a command
	// that only reads, which the real Git runs.
	args, err := branchOptions.parse(c.args)
	if err != nil {
		return err
	}
	names := slices.Concat(args.args, args.paths)
	deletes := args.has("--delete") || args.has("-D")
	lists := !deletes && (len(names) == 0 || args.has("--list"))

	// Read what is checked out.
	if err := c.connect(ctx); err != nil {
		if lists || args.has("--show-current") {
			return c.orRealGit(err)
		}
		return err
	}
	h, err := c.co.readHead(ctx)
	if err != nil {
		return err
	}

	// Choose what to do.
	switch {
	case args.has("--show-current"):
		if h.ref != "" {
			c.println(h.branch())
		}
		return nil
	case deletes:
		return c.deleteBranches(ctx, h, names, args.has("-D") || args.has("--force"), args.has("--quiet"))
	case lists:
		return c.listBranches(ctx, h, names)
	case args.has("--force"):
		return refusef("git branch: moving a branch is not supported in a Spacewave checkout")
	case len(names) > 2:
		return fatalf("too many arguments")
	}

	// Create the branch at a revision, or at HEAD.
	start := "HEAD"
	if len(names) == 2 {
		start = names[1]
	}
	if start == "HEAD" && h.commit == "" {
		return fatalf("not a valid object name: '%s'", h.branch())
	}
	resp, err := c.co.resolve(ctx, h, start)
	if err != nil {
		return err
	}
	_, err = c.co.repo.CreateBranch(ctx, &s4wave_git.CreateBranchRequest{Name: names[0], StartRef: resp.GetCommitHash()})
	return err
}

// listBranches prints the branches that match one of the patterns, or all of
// them without patterns.
func (c *command) listBranches(ctx context.Context, h *head, patterns []string) error {
	// Read the branches.
	refs, err := c.co.repo.ListRefs(ctx, &s4wave_git.ListRefsRequest{})
	if err != nil {
		return err
	}

	// Select those that match, by name.
	var names []string
	for _, ref := range refs.GetBranches() {
		matched := len(patterns) == 0
		for _, pattern := range patterns {
			ok, _ := path.Match(pattern, ref.GetName())
			matched = matched || ok
		}
		if matched {
			names = append(names, ref.GetName())
		}
	}
	slices.Sort(names)

	// Mark what is checked out.
	if h.ref == "" && len(patterns) == 0 {
		c.printf("* (HEAD detached at %s)\n", shortHash(h.commit))
	}
	for _, name := range names {
		mark := " "
		if name == h.branch() {
			mark = "*"
		}
		c.printf("%s %s\n", mark, name)
	}
	return nil
}

// deleteBranches deletes branches. Without force it keeps a branch whose
// commits HEAD does not contain.
func (c *command) deleteBranches(ctx context.Context, h *head, names []string, force, quiet bool) error {
	// Require a name.
	if len(names) == 0 {
		return fatalf("branch name required")
	}

	// Delete each branch, and report every failure.
	failed := false
	for _, name := range names {
		if name == h.branch() {
			c.errorln("error: cannot delete branch '" + name + "' used by worktree at '" + c.co.root + "'")
			failed = true
			continue
		}

		// Without a commit HEAD contains no branch. The call would read the
		// empty commit as permission to delete an unmerged one.
		if !force && h.commit == "" {
			c.errorln("error: the branch '" + name + "' is not fully merged")
			failed = true
			continue
		}
		req := &s4wave_git.DeleteBranchRequest{Name: name}
		if !force {
			req.MergedInto = h.commit
		}
		resp, err := c.co.repo.DeleteBranch(ctx, req)
		if err != nil {
			c.errorln("error: " + err.Error())
			failed = true
			continue
		}
		if !quiet {
			c.printf("Deleted branch %s (was %s).\n", name, shortHash(resp.GetCommitHash()))
		}
	}
	if failed {
		return &exitError{code: exitFailure}
	}
	return nil
}
