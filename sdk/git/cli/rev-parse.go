//go:build !js

package git_cli

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-git/go-git/v6/plumbing"
	"github.com/pkg/errors"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

// revParseOptions are the options of git rev-parse that change how revisions
// are printed.
type revParseOptions struct {
	// verify requires exactly one revision.
	verify bool
	// quiet fails without a message when verify does.
	quiet bool
	// abbrevRef prints the name of a branch instead of a commit.
	abbrevRef bool
	// fullRef prints the full name of a branch instead of a commit.
	fullRef bool
	// length is the length of the printed hashes, or zero for all of it.
	length int
}

// revParse runs git rev-parse. Its options print in the order given, so it does
// not use the common parser.
func (c *command) revParse(ctx context.Context) error {
	// Handle the arguments first, so nothing is printed when one of them needs
	// the real Git.
	opts := &revParseOptions{}
	var lines, revs []string
	for _, arg := range c.args {
		// Print a fact about the checkout.
		if line, ok := c.checkoutFact(arg); ok {
			lines = append(lines, line)
			continue
		}

		// Set how the revisions are printed.
		if strings.HasPrefix(arg, "-") {
			if err := opts.set(arg); err != nil {
				return err
			}
			continue
		}
		revs = append(revs, arg)
	}
	if opts.verify && len(revs) != 1 {
		return opts.refuse()
	}

	// Resolve the revisions.
	if len(revs) != 0 {
		if err := c.connect(ctx); err != nil {
			return c.orRealGit(err)
		}
		h, err := c.co.readHead(ctx)
		if err != nil {
			return err
		}
		for _, rev := range revs {
			line, err := c.revParseOne(ctx, h, rev, opts)
			var exit *exitError
			if opts.verify && errors.As(err, &exit) {
				return opts.refuse()
			}
			if err != nil {
				return err
			}
			lines = append(lines, line)
		}
	}

	// Print everything.
	for _, line := range lines {
		c.println(line)
	}
	return nil
}

// checkoutFact returns the line that an option of git rev-parse prints about
// the checkout.
func (c *command) checkoutFact(arg string) (string, bool) {
	switch arg {
	case "--show-toplevel":
		return c.co.root, true
	case "--git-dir", "--git-common-dir":
		if c.co.prefix == "" {
			return ".git", true
		}
		return c.co.gitDir(), true
	case "--absolute-git-dir":
		return c.co.gitDir(), true
	case "--is-inside-work-tree":
		return strconv.FormatBool(!c.insideGitDir()), true
	case "--is-inside-git-dir":
		return strconv.FormatBool(c.insideGitDir()), true
	case "--is-bare-repository", "--is-shallow-repository":
		return "false", true
	case "--show-object-format":
		return "sha1", true
	case "--show-prefix":
		if c.co.prefix == "" {
			return "", true
		}
		return c.co.prefix + "/", true
	case "--show-cdup":
		if c.co.prefix == "" {
			return "", true
		}
		return strings.Repeat("../", strings.Count(c.co.prefix, "/")+1), true
	default:
		return "", false
	}
}

// insideGitDir reports whether the working directory is in .git.
func (c *command) insideGitDir() bool {
	return c.co.prefix == ".git" || strings.HasPrefix(c.co.prefix, ".git"+string(filepath.Separator))
}

// set applies one option.
func (o *revParseOptions) set(arg string) error {
	name, value, _ := strings.Cut(arg, "=")
	switch name {
	case "--verify":
		o.verify = true
	case "-q", "--quiet":
		o.quiet = true
	case "--symbolic-full-name":
		o.fullRef = true
	case "--abbrev-ref":
		if value != "" {
			return unsupportedError(arg)
		}
		o.abbrevRef = true
	case "--short":
		// Asking for a short hash also asks for a single revision.
		o.verify = true
		o.length = abbrevLength
		if value != "" {
			length, err := strconv.Atoi(value)
			if err != nil {
				return unsupportedError(arg)
			}
			o.length = max(4, length)
		}
	default:
		return unsupportedError(arg)
	}
	return nil
}

// refuse returns the error for an argument that is not a single revision.
func (o *revParseOptions) refuse() error {
	if o.quiet {
		return &exitError{code: exitFailure}
	}
	return fatalf("Needed a single revision")
}

// revParseOne returns the line for one revision.
func (c *command) revParseOne(ctx context.Context, h *head, rev string, opts *revParseOptions) (string, error) {
	// Print the name of a branch.
	if opts.abbrevRef || opts.fullRef {
		return c.refName(ctx, h, rev, opts)
	}

	// Ranges and annotated tags name something else than one commit.
	if strings.Contains(rev, "..") || strings.HasPrefix(rev, "^") {
		return "", unsupportedError("rev-parse of " + rev)
	}
	name, wantsTree := strings.CutSuffix(rev, "^{tree}")
	if !strings.HasSuffix(name, "}") && !wantsTree {
		refs, err := c.co.repo.ListRefs(ctx, &s4wave_git.ListRefsRequest{})
		if err != nil {
			return "", err
		}
		for _, tag := range refs.GetTags() {
			if tag.GetName() == strings.TrimPrefix(strings.TrimPrefix(name, "refs/"), "tags/") {
				return "", unsupportedError("rev-parse of tag " + rev)
			}
		}
	}

	// Print a full hash without looking for the object, as Git does.
	hash := name
	if wantsTree || !plumbing.IsHash(name) {
		resp, err := c.co.resolve(ctx, h, name)
		if err != nil {
			return "", err
		}
		hash = resp.GetCommitHash()
		if wantsTree {
			hash = resp.GetTreeHash()
		}
	}
	if opts.length != 0 {
		hash = hash[:min(len(hash), opts.length)]
	}
	return hash, nil
}

// refName returns the name of the branch that a revision names.
func (c *command) refName(ctx context.Context, h *head, rev string, opts *revParseOptions) (string, error) {
	// Name the checked-out branch, or HEAD when it is detached.
	var ref string
	if rev == "HEAD" || rev == "@" {
		if h.commit == "" {
			return "", unknownRevision(rev)
		}
		ref = h.ref
		if ref == "" {
			return "HEAD", nil
		}
	} else {
		// Name another branch only when it exists.
		ref = string(plumbing.NewBranchReferenceName(strings.TrimPrefix(rev, "refs/heads/")))
		resp, err := c.co.repo.ResolveRef(ctx, &s4wave_git.ResolveRefRequest{RefName: ref})
		if err != nil {
			return "", err
		}
		if resp.GetNotFound() {
			return "", unsupportedError("the name of " + rev)
		}
	}
	if opts.fullRef {
		return ref, nil
	}
	return strings.TrimPrefix(ref, "refs/heads/"), nil
}
