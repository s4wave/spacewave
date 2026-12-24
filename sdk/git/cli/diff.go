//go:build !js

package git_cli

import (
	"context"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/format/diff"
	"github.com/pkg/errors"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

// diffOptions are the options of git diff.
var diffOptions = options{
	"--staged --cached":           noArg,
	"--stat":                      noArg,
	"--shortstat":                 noArg,
	"--numstat":                   noArg,
	"--name-only":                 noArg,
	"--name-status":               noArg,
	"--exit-code":                 noArg,
	"-q --quiet":                  noArg,
	"-u --patch -p":               noArg,
	"-U --unified":                needsArg,
	"-z":                          noArg,
	"--no-color":                  noArg,
	"--no-ext-diff --no-textconv": noArg,
	"--no-renames":                noArg,
	"-M --find-renames":           mayArg,
	"--full-index":                noArg,
}

// fileDiff is one changed file with both versions of its content.
type fileDiff struct {
	// change names the file and its versions.
	change *s4wave_git.FileChange
	// before is the old content.
	before []byte
	// after is the new content.
	after []byte
}

// diffSource is a list of changes and where their new content is.
type diffSource struct {
	// changes are the changed files, by path.
	changes []*s4wave_git.FileChange
	// inCheckout are the paths whose new content is the file in the checkout.
	// The other content is in the repository.
	inCheckout map[string]bool
}

// diff runs git diff.
func (c *command) diff(ctx context.Context) error {
	// Parse the arguments.
	args, err := diffOptions.parse(c.args)
	if err != nil {
		return err
	}
	contextLines := diff.DefaultContextLines
	if value, ok := args.last("--unified"); ok {
		contextLines, err = strconv.Atoi(value)
		if err != nil || contextLines < 0 {
			return fatalf("invalid number of context lines '%s'", value)
		}
	}

	// Find the changes. Without a connection the real Git does.
	if err := c.connect(ctx); err != nil {
		return c.orRealGit(err)
	}
	source, err := c.diffSource(ctx, args)
	if err != nil {
		return err
	}

	// Print them. The exit code can say whether there are any.
	quiet := args.has("--quiet")
	if !quiet {
		if err := c.printDiff(ctx, source, args, contextLines); err != nil {
			return err
		}
	}
	if len(source.changes) != 0 && (quiet || args.has("--exit-code")) {
		return &exitError{code: exitFailure}
	}
	return nil
}

// diffSource finds the changes that the arguments of git diff select.
func (c *command) diffSource(ctx context.Context, args *arguments) (*diffSource, error) {
	// Tell the revisions from the paths.
	h, err := c.co.readHead(ctx)
	if err != nil {
		return nil, err
	}
	revs, names, err := c.splitRevisions(ctx, h, args)
	if err != nil {
		return nil, err
	}
	paths, err := c.parsePaths(names)
	if err != nil {
		return nil, err
	}

	// Compare the versions that the revisions name.
	source := &diffSource{}
	cached := args.has("--cached")
	switch {
	case len(revs) == 2 && !cached:
		source.changes, err = c.co.treeChanges(ctx, revs[0], revs[1])
	case len(revs) == 1 && cached:
		source.changes, err = c.co.stagedChanges(ctx, revs[0])
	case len(revs) == 0 && cached:
		source.changes, err = c.co.stagedChanges(ctx, "")
	case len(revs) == 1:
		source, err = c.diffWithFiles(ctx, revs[0], paths)
	case len(revs) == 0:
		source, err = c.diffWithFiles(ctx, "", paths)
	default:
		return nil, unsupportedError("this combination of revisions")
	}
	if err != nil {
		return nil, err
	}

	// Keep the selected files.
	source.changes = slices.DeleteFunc(source.changes, func(change *s4wave_git.FileChange) bool {
		return !paths.matches(change.GetPath())
	})
	return source, nil
}

// splitRevisions splits the arguments of git diff into the commits of its
// revisions and the paths.
func (c *command) splitRevisions(ctx context.Context, h *head, args *arguments) ([]string, []string, error) {
	// Read revisions until an argument is none.
	var revs []string
	for i, arg := range args.args {
		// Split a range, whose missing end is HEAD.
		if strings.Contains(arg, "...") {
			return nil, nil, unsupportedError("range " + arg)
		}
		names := []string{arg}
		if from, to, ok := strings.Cut(arg, ".."); ok && !strings.HasPrefix(arg, "..") {
			names = []string{from, to}
			if to == "" {
				names[1] = "HEAD"
			}
		}

		// A name that exists as a file is a path unless "--" says otherwise.
		var commits []string
		for _, name := range names {
			resp, err := c.co.resolve(ctx, h, name)
			if err != nil {
				var exit *exitError
				if !args.dashes && errors.As(err, &exit) && c.isPath(arg) {
					return revs, slices.Concat(args.args[i:], args.paths), nil
				}
				return nil, nil, err
			}
			commits = append(commits, resp.GetCommitHash())
		}
		revs = append(revs, commits...)
	}
	return revs, args.paths, nil
}

// isPath reports whether an argument names an existing file, or can as a
// wildcard.
func (c *command) isPath(arg string) bool {
	if strings.HasPrefix(arg, ":") || strings.ContainsAny(arg, "*?[") {
		return true
	}
	_, err := os.Lstat(c.abs(arg))
	return err == nil
}

// diffWithFiles returns the changes from a commit to the files of the checkout.
// An empty commit is the index.
func (c *command) diffWithFiles(ctx context.Context, commit string, paths pathspec) (*diffSource, error) {
	// Compare the index with the files.
	scan, err := c.scan(ctx, scanOptions{paths: paths})
	if err != nil {
		return nil, err
	}
	source := &diffSource{inCheckout: make(map[string]bool)}
	byPath := make(map[string]*s4wave_git.FileChange)
	for i := range scan.changes {
		change := scan.changes[i].fileChange()
		byPath[change.GetPath()] = change
		source.inCheckout[change.GetPath()] = true
	}

	// Start from the version of the commit where the index has another one.
	if commit != "" {
		staged, err := c.co.stagedChanges(ctx, commit)
		if err != nil {
			return nil, err
		}
		for _, change := range staged {
			work, ok := byPath[change.GetPath()]
			if !ok {
				byPath[change.GetPath()] = change
				continue
			}
			work.OldHash, work.OldMode = change.GetOldHash(), change.GetOldMode()
		}
	}

	// Drop the files that are back at the version of the commit.
	for _, change := range byPath {
		if change.GetOldHash() != change.GetNewHash() || change.GetOldMode() != change.GetNewMode() {
			source.changes = append(source.changes, change)
		}
	}
	slices.SortFunc(source.changes, func(a, b *s4wave_git.FileChange) int { return strings.Compare(a.GetPath(), b.GetPath()) })
	return source, nil
}

// printDiff prints the changes in the format that the arguments select.
func (c *command) printDiff(ctx context.Context, source *diffSource, args *arguments, contextLines int) error {
	// Print only the names.
	end := "\n"
	if args.has("-z") {
		end = "\x00"
	}
	if args.has("--name-only") || args.has("--name-status") {
		for _, change := range source.changes {
			name := change.GetPath()
			if end == "\n" {
				name = c.quote(name, false)
			}
			if args.has("--name-status") {
				separator := "\t"
				if end != "\n" {
					separator = end
				}
				name = string(changeLetter(change)) + separator + name
			}
			c.printf("%s%s", name, end)
		}
		return nil
	}

	// Count the lines of each file.
	stat, short, num := args.has("--stat"), args.has("--shortstat"), args.has("--numstat")
	if stat || short || num {
		var stats []fileStat
		if err := c.eachDiff(ctx, source, func(file *fileDiff) error {
			stats = append(stats, file.stat())
			return nil
		}); err != nil {
			return err
		}
		if num {
			c.printNumStat(stats, end)
		}
		if stat {
			c.printStat(stats)
		}
		if stat || short {
			c.printStatTotal(stats)
		}
		if !args.has("--patch") {
			return nil
		}
		c.println("")
	}

	// Print the patch of each file.
	return c.eachDiff(ctx, source, func(file *fileDiff) error {
		// The quotes of a quoted path enclose the prefix too.
		encoder := diff.NewUnifiedEncoder(c.Stdout, contextLines)
		name := c.quotePlain(file.change.GetPath())
		if rest, ok := strings.CutPrefix(name, "\""); ok {
			encoder.SetSrcPrefix("\"a/").SetDstPrefix("\"b/")
			name = rest
		}
		return errors.Wrap(encoder.Encode(file.patch(name)), "print the patch")
	})
}

// quotePlain quotes a path when Git does so in a patch.
func (c *command) quotePlain(name string) string {
	return c.quote(name, false)
}

// eachDiff calls fn with the content of every change, in order.
func (c *command) eachDiff(ctx context.Context, source *diffSource, fn func(file *fileDiff) error) error {
	// Open the checkout for the new content.
	root, err := os.OpenRoot(c.co.root)
	if err != nil {
		return err
	}
	defer root.Close()

	// Hold the content of a few files at a time.
	for batch := range slices.Chunk(source.changes, diffBatch) {
		// Find where the content of each version goes.
		files := make([]fileDiff, len(batch))
		var hashes []string
		var targets []*[]byte
		for i, change := range batch {
			file := &files[i]
			file.change = change
			if blob := versionBlob(change.GetOldHash(), change.GetOldMode(), &file.before); blob != "" {
				hashes, targets = append(hashes, blob), append(targets, &file.before)
			}
			if source.inCheckout[change.GetPath()] && change.GetNewHash() != "" {
				file.after, err = readContent(root, change.GetPath(), change.GetNewMode())
				if err != nil {
					return err
				}
				continue
			}
			if blob := versionBlob(change.GetNewHash(), change.GetNewMode(), &file.after); blob != "" {
				hashes, targets = append(hashes, blob), append(targets, &file.after)
			}
		}

		// Read the blobs and report the files.
		if err := c.co.readBlobs(ctx, hashes, func(i int, content []byte) error {
			*targets[i] = content
			return nil
		}); err != nil {
			return err
		}
		for i := range files {
			if err := fn(&files[i]); err != nil {
				return err
			}
		}
	}
	return nil
}

// diffBatch is how many changed files a diff holds in memory.
const diffBatch = 64

// versionBlob returns the hash of the blob to read for one version of a file. A
// missing file has none, and neither has a submodule, whose commit it writes to
// content.
func versionBlob(hash string, mode uint32, content *[]byte) string {
	if hash != "" && filemode.FileMode(mode) == filemode.Submodule {
		*content = []byte("Subproject commit " + hash + "\n")
		return ""
	}
	return hash
}
