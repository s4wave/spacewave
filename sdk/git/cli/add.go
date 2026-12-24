//go:build !js

package git_cli

import (
	"context"
	"os"
	"slices"
	"strings"

	"github.com/pkg/errors"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

const (
	// maxStageBytes bounds the content one call stages. The worktree refuses a
	// larger file.
	maxStageBytes = s4wave_git.MaxStageFileBytes
	// stageFileBytes is about what a file adds to a call besides its content.
	stageFileBytes = 64
)

// addOptions are the options of git add.
var addOptions = options{
	"-A --no-ignore-removal --all": noArg,
	"-u --update":                  noArg,
	"-f --force":                   noArg,
	"-n --dry-run":                 noArg,
	"-v --verbose":                 noArg,
}

// add runs git add.
func (c *command) add(ctx context.Context) error {
	// Parse the arguments.
	args, err := addOptions.parse(c.args)
	if err != nil {
		return c.orRefuse(err)
	}
	names := slices.Concat(args.args, args.paths)
	if len(names) == 0 && !args.has("--all") && !args.has("--update") {
		return &exitError{message: "Nothing specified, nothing added."}
	}
	paths, err := c.parsePaths(names)
	if err != nil {
		return c.orRefuse(err)
	}
	if err := c.connect(ctx); err != nil {
		return err
	}

	// Find the files that differ from the index.
	opts := scanOptions{paths: paths, untracked: untrackedAll, ignored: args.has("--force")}
	if args.has("--update") {
		opts.untracked = untrackedNone
	}
	scan, err := c.scan(ctx, opts)
	if err != nil {
		return err
	}
	if err := c.checkAdded(ctx, paths, scan); err != nil {
		return err
	}

	// Print the files, and stage them unless this is a dry run.
	changes := newStageChanges(scan)
	if args.has("--verbose") || args.has("--dry-run") {
		for _, name := range changes.files {
			c.printf("add '%s'\n", name)
		}
		for _, name := range changes.removed {
			c.printf("remove '%s'\n", name)
		}
	}
	if args.has("--dry-run") {
		return nil
	}
	return c.stage(ctx, changes)
}

// orRefuse turns an argument that a command does not support into a refusal.
// The real Git cannot run a command that changes the repository.
func (c *command) orRefuse(err error) error {
	if isUnsupported(err) {
		return refusef("git %s: %s", c.name, err.Error())
	}
	return err
}

// checkAdded refuses a path that names nothing, or only an ignored file.
func (c *command) checkAdded(ctx context.Context, paths pathspec, scan *scanResult) error {
	// Check each path on its own.
	var ignored []string
	for i := range paths {
		// A path that selects a changed file is fine.
		item := &paths[i]
		if item.path == "" || scan.selects(item) {
			continue
		}

		// So is one that selects an unchanged file.
		req := &s4wave_git.ListIndexEntriesRequest{}
		if item.pattern == nil {
			req.Paths = []string{item.path}
		}
		entries, _, err := c.co.indexEntries(ctx, req)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(entries, func(ent *s4wave_git.IndexEntry) bool { return item.matches(ent.GetPath()) }) {
			continue
		}

		// Tell an ignored file and an empty directory from a missing one.
		info, err := os.Lstat(c.abs(item.arg))
		if err != nil {
			return fatalf("pathspec '%s' did not match any files", item.arg)
		}
		if !info.IsDir() {
			ignored = append(ignored, item.path)
		}
	}

	// Name the ignored files together.
	if len(ignored) != 0 {
		return &exitError{code: exitFailure, message: "The following paths are ignored by one of your .gitignore files:\n" +
			strings.Join(ignored, "\n") + "\nhint: Use -f if you really want to add them."}
	}
	return nil
}

// selects reports whether a path selects a file that the scan found.
func (r *scanResult) selects(item *pathItem) bool {
	return slices.ContainsFunc(r.untracked, item.matches) ||
		slices.ContainsFunc(r.changes, func(change workChange) bool { return item.matches(change.staged.GetPath()) }) ||
		slices.ContainsFunc(r.unmerged, item.matches)
}

// stageChanges are the index entries to bring up to date with the files.
type stageChanges struct {
	// files are the paths to read and stage.
	files []string
	// removed are the paths to remove from the index.
	removed []string
}

// newStageChanges returns the changes that a scan found.
func newStageChanges(scan *scanResult) *stageChanges {
	// Split the changes by whether the file still exists.
	out := &stageChanges{}
	for _, change := range scan.changes {
		if change.file == nil {
			out.removed = append(out.removed, change.staged.GetPath())
			continue
		}
		out.files = append(out.files, change.staged.GetPath())
	}

	// Staging a file resolves its conflict. One that is gone is removed.
	out.files = append(out.files, scan.unmerged...)
	for _, name := range scan.untracked {
		if !strings.HasSuffix(name, "/") {
			out.files = append(out.files, name)
		}
	}
	slices.Sort(out.files)
	return out
}

// stage sends the changed files to the worktree. It makes one call for each
// maxStageBytes of content, so a failure can leave a part staged.
func (c *command) stage(ctx context.Context, changes *stageChanges) error {
	// Open the checkout.
	root, err := os.OpenRoot(c.co.root)
	if err != nil {
		return err
	}
	defer root.Close()

	// Send what is collected so far.
	req := &s4wave_git.StageFilesRequest{}
	size := 0
	send := func() error {
		// Leave out an empty call.
		if len(req.GetFiles()) == 0 && len(req.GetRemovedPaths()) == 0 {
			return nil
		}
		_, err := c.co.worktree.StageFiles(ctx, req)
		req, size = &s4wave_git.StageFilesRequest{}, 0
		return err
	}

	// Remove the paths first, which makes room for the files in their place.
	for _, name := range changes.removed {
		if size > maxStageBytes {
			if err := send(); err != nil {
				return err
			}
		}
		req.RemovedPaths = append(req.RemovedPaths, name)
		size += len(name) + stageFileBytes
	}

	// Add the files.
	for _, name := range changes.files {
		// Read the file with its mode. One that is gone is removed.
		file, err := c.readStageFile(root, name)
		if err != nil {
			return err
		}
		if file == nil {
			req.RemovedPaths = append(req.RemovedPaths, name)
			continue
		}

		// Send the files collected so far when this one does not fit.
		fileSize := len(file.GetContent()) + len(name) + stageFileBytes
		if size+fileSize > maxStageBytes {
			if err := send(); err != nil {
				return err
			}
		}
		req.Files = append(req.Files, file)
		size += fileSize
	}
	return send()
}

// readStageFile reads a file to stage. It returns nil when there is none.
func (c *command) readStageFile(root *os.Root, name string) (*s4wave_git.StageFile, error) {
	// Look at the file itself, not at the target of a symlink.
	info, err := root.Lstat(name)
	if isMissing(err) || err == nil && !isFile(info.Mode().Type()) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	// Without executable bits every file is a plain one.
	mode := workMode(info.Mode())
	if isRegular(mode) && !c.config.getBool("core.fileMode", true) {
		mode = regularMode(0)
	}

	// Refuse a file that no call can carry.
	content, err := readContentLimit(root, name, mode, maxStageBytes)
	if err != nil {
		return nil, errors.Wrap(err, "read "+name)
	}
	if len(content) > maxStageBytes {
		return nil, refusef("%s: the file is larger than the %d MiB that one call can stage", name, maxStageBytes>>20)
	}
	return &s4wave_git.StageFile{Path: name, Mode: mode, Content: content}, nil
}
