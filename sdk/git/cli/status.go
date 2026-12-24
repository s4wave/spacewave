//go:build !js

package git_cli

import (
	"context"
	"slices"
	"strings"

	"github.com/go-git/go-git/v6/plumbing/filemode"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

// statusOptions are the options of git status.
var statusOptions = options{
	"-s --short":                     noArg,
	"-b --branch":                    noArg,
	"--long":                         noArg,
	"-z":                             noArg,
	"--porcelain":                    mayArg,
	"-u --untracked-files":           mayArg,
	"--no-renames --no-ahead-behind": noArg,
	"--ahead-behind":                 noArg,
	"--no-column":                    noArg,
	"--ignore-submodules":            mayArg,
	"-M --find-renames":              mayArg,
}

// fileStatus is the status of one path.
type fileStatus struct {
	// path is the path of the file. A directory ends with a slash.
	path string
	// staged is the letter of the change from HEAD to the index, or a space.
	staged byte
	// work is the letter of the change from the index to the file, or a space.
	work byte
}

// workStatus is the status of the checkout.
type workStatus struct {
	// head is what the worktree has checked out.
	head *head
	// files are the files that differ, by path, with the untracked ones last.
	files []fileStatus
}

// readStatus compares HEAD, the index and the files.
//
// It calls the worktree for HEAD, for the staged changes and for the index
// entries of the files it compares, and changes nothing.
func (c *command) readStatus(ctx context.Context, opts scanOptions) (*workStatus, error) {
	// Compare the index with HEAD and with the files.
	h, err := c.co.readHead(ctx)
	if err != nil {
		return nil, err
	}
	staged, err := c.co.stagedChanges(ctx, "")
	if err != nil {
		return nil, err
	}
	scan, err := c.scan(ctx, opts)
	if err != nil {
		return nil, err
	}

	// Combine both changes of each path.
	byPath := make(map[string]*fileStatus)
	at := func(name string) *fileStatus {
		if byPath[name] == nil {
			byPath[name] = &fileStatus{path: name, staged: ' ', work: ' '}
		}
		return byPath[name]
	}
	for _, change := range staged {
		if opts.paths.matches(change.GetPath()) {
			at(change.GetPath()).staged = changeLetter(change)
		}
	}
	for _, change := range scan.changes {
		at(change.staged.GetPath()).work = changeLetter(change.fileChange())
	}
	for _, name := range scan.unmerged {
		*at(name) = fileStatus{path: name, staged: 'U', work: 'U'}
	}

	// List the tracked files before the untracked ones.
	status := &workStatus{head: h}
	for _, file := range byPath {
		status.files = append(status.files, *file)
	}
	slices.SortFunc(status.files, func(a, b fileStatus) int { return strings.Compare(a.path, b.path) })
	for _, name := range scan.untracked {
		status.files = append(status.files, fileStatus{path: name, staged: '?', work: '?'})
	}
	return status, nil
}

// changeLetter returns the letter Git prints for a change.
func changeLetter(change *s4wave_git.FileChange) byte {
	switch {
	case change.GetOldHash() == "":
		return 'A'
	case change.GetNewHash() == "":
		return 'D'
	case fileType(change.GetOldMode()) != fileType(change.GetNewMode()):
		return 'T'
	default:
		return 'M'
	}
}

// fileType returns the type of a Git file mode, without its permissions.
func fileType(mode uint32) filemode.FileMode {
	if isRegular(mode) {
		return filemode.Regular
	}
	return filemode.FileMode(mode)
}

// fileChange returns the change from the index to the file.
func (w *workChange) fileChange() *s4wave_git.FileChange {
	change := &s4wave_git.FileChange{Path: w.staged.GetPath(), OldHash: w.staged.GetHash(), OldMode: w.staged.GetMode()}
	if w.file != nil {
		change.NewHash, change.NewMode = w.file.hash, w.file.mode
	}
	return change
}

// status runs git status.
func (c *command) status(ctx context.Context) error {
	// Parse the arguments.
	args, err := statusOptions.parse(c.args)
	if err != nil {
		return err
	}
	porcelain, isPorcelain := args.last("--porcelain")
	if porcelain != "" && porcelain != "v1" && porcelain != "1" {
		return unsupportedError("--porcelain=" + porcelain)
	}

	// Select the files to compare.
	opts := scanOptions{}
	opts.untracked, err = c.untrackedMode(args)
	if err != nil {
		return err
	}
	opts.paths, err = c.parsePaths(slices.Concat(args.args, args.paths))
	if err != nil {
		return err
	}

	// Read the status. Without a connection the real Git reads it.
	if err := c.connect(ctx); err != nil {
		return c.orRealGit(err)
	}
	status, err := c.readStatus(ctx, opts)
	if err != nil {
		return err
	}

	// Print it. The script format never depends on the working directory.
	terminated := args.has("-z")
	if !isPorcelain && !terminated && !args.has("--short") {
		c.printStatus(status)
		return nil
	}
	c.printShortStatus(status, args.has("--branch"), terminated, isPorcelain || terminated)
	return nil
}

// untrackedMode returns how git status reports untracked files.
func (c *command) untrackedMode(args *arguments) (untrackedMode, error) {
	// The option without a value means all.
	value, ok := args.last("--untracked-files")
	if !ok {
		value = c.config.get("status.showUntrackedFiles")
		if value == "" {
			value = "normal"
		}
	}
	switch value {
	case "", "all":
		return untrackedAll, nil
	case "normal", "true":
		return untrackedNormal, nil
	case "no", "false":
		return untrackedNone, nil
	default:
		return 0, fatalf("Invalid untracked files mode '%s'", value)
	}
}

// printShortStatus prints one line for each file.
func (c *command) printShortStatus(status *workStatus, branch, terminated, fromTop bool) {
	// End each line as requested.
	end := "\n"
	if terminated {
		end = "\x00"
	}

	// Name the branch.
	if branch {
		switch {
		case status.head.ref == "":
			c.printf("## HEAD (no branch)%s", end)
		case status.head.commit == "":
			c.printf("## No commits yet on %s%s", status.head.branch(), end)
		default:
			c.printf("## %s%s", status.head.branch(), end)
		}
	}

	// Print the files. The line format separates names with spaces, so it quotes
	// a name that contains one.
	for _, file := range status.files {
		name := file.path
		if !fromTop {
			name = c.co.relative(name)
		}
		if !terminated {
			name = c.quote(name, true)
		}
		c.printf("%c%c %s%s", file.staged, file.work, name, end)
	}
}

// printStatus prints the status for a person.
func (c *command) printStatus(status *workStatus) {
	// Name the branch.
	if status.head.ref == "" {
		c.printf("HEAD detached at %s\n", shortHash(status.head.commit))
	} else {
		c.printf("On branch %s\n", status.head.branch())
	}
	if status.head.commit == "" {
		c.printf("\nNo commits yet\n\n")
	}

	// Print the files in the order of the work that remains.
	staged := c.printSection(status, "Changes to be committed:",
		"  (use \"git restore --staged <file>...\" to unstage)",
		func(file fileStatus) string { return statusLabel(file.staged) })
	unmerged := c.printSection(status, "Unmerged paths:",
		"  (use \"git add <file>...\" to mark resolution)",
		func(file fileStatus) string {
			if file.staged != 'U' {
				return ""
			}
			return "both modified:   "
		})
	changed := c.printSection(status, "Changes not staged for commit:",
		"  (use \"git add <file>...\" to update what will be committed)\n"+
			"  (use \"git restore <file>...\" to discard changes in working directory)",
		func(file fileStatus) string { return statusLabel(file.work) })
	untracked := c.printSection(status, "Untracked files:",
		"  (use \"git add <file>...\" to include in what will be committed)",
		func(file fileStatus) string {
			if file.staged != '?' {
				return ""
			}
			return "\t"
		})

	// Say what a commit would do.
	switch {
	case staged:
	case changed || unmerged:
		c.println("no changes added to commit (use \"git add\" and/or \"git commit -a\")")
	case untracked:
		c.println("nothing added to commit but untracked files present (use \"git add\" to track)")
	case status.head.commit == "":
		c.println("nothing to commit (create/copy files and use \"git add\" to track)")
	default:
		c.println("nothing to commit, working tree clean")
	}
}

// printSection prints the files that label selects, and reports whether there
// are any. label returns an empty string for the others.
func (c *command) printSection(status *workStatus, title, hint string, label func(file fileStatus) string) bool {
	// Print the title before the first file.
	printed := false
	for _, file := range status.files {
		text := label(file)
		if text == "" {
			continue
		}
		if !printed {
			c.println(title)
			c.println(hint)
			printed = true
		}
		c.printf("\t%s%s\n", strings.TrimPrefix(text, "\t"), c.quote(c.co.relative(file.path), false))
	}

	// Separate the sections.
	if printed {
		c.println("")
	}
	return printed
}

// statusLabel returns the text printed before a file with a change, or an empty
// string for a letter that is no change of a tracked file.
func statusLabel(letter byte) string {
	switch letter {
	case 'A':
		return "new file:   "
	case 'M':
		return "modified:   "
	case 'D':
		return "deleted:    "
	case 'T':
		return "typechange: "
	default:
		return ""
	}
}

// quote quotes a path that contains special characters, as Git does.
func (c *command) quote(name string, spaces bool) string {
	return quotePath(name, c.config.getBool("core.quotePath", true), spaces)
}

// quotePath quotes a path in the syntax of a C string when it holds a control
// character, a quote or a backslash. It also does so for a byte outside ASCII
// when bytes is set, and for a space when spaces is set.
func quotePath(name string, bytes, spaces bool) string {
	// Escape each special byte.
	var out strings.Builder
	quoted := spaces && strings.ContainsRune(name, ' ')
	for i := range len(name) {
		ch := name[i]
		escape := strings.IndexByte("\a\b\t\n\v\f\r\"\\", ch)
		switch {
		case escape >= 0:
			out.WriteByte('\\')
			out.WriteByte("abtnvfr\"\\"[escape])
		case ch < ' ' || ch == 0x7f || ch > 0x7f && bytes:
			out.WriteByte('\\')
			out.WriteByte('0' + ch>>6)
			out.WriteByte('0' + ch>>3&7)
			out.WriteByte('0' + ch&7)
		default:
			out.WriteByte(ch)
			continue
		}
		quoted = true
	}
	if !quoted {
		return name
	}
	return "\"" + out.String() + "\""
}

// shortHash abbreviates a hash.
func shortHash(hash string) string {
	return hash[:min(len(hash), abbrevLength)]
}

// abbrevLength is the length of an abbreviated hash.
const abbrevLength = 7
