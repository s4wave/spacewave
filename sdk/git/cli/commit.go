//go:build !js

package git_cli

import (
	"context"
	"io"
	"os"
	"strings"
	"time"

	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

// commitOptions are the options of git commit.
var commitOptions = options{
	"-m --message":   needsArg,
	"-F --file":      needsArg,
	"-a --all":       noArg,
	"-s --signoff":   noArg,
	"-n --no-verify": noArg,
	"-q --quiet":     noArg,
	"--author":       needsArg,
	"--date":         needsArg,
	"--allow-empty":  noArg,
	"--no-gpg-sign":  noArg,
	"--no-edit":      noArg,
}

// commit runs git commit.
func (c *command) commit(ctx context.Context) error {
	// Prepare the commit before changing anything.
	args, err := commitOptions.parse(c.args)
	if err == nil && len(args.args)+len(args.paths) != 0 {
		err = unsupportedError("committing only some paths")
	}
	if err != nil {
		return c.orRefuse(err)
	}
	message, err := c.commitMessage(args)
	if err != nil {
		return err
	}
	req, err := c.commitRequest(args)
	if err != nil {
		return err
	}

	// Remember HEAD, so a commit made meanwhile rejects this one.
	if err := c.connect(ctx); err != nil {
		return err
	}
	h, err := c.co.readHead(ctx)
	if err != nil {
		return err
	}
	req.ExpectedHead = h.commit

	// Stage the tracked files. The hooks and the commit then see them.
	if args.has("--all") {
		scan, err := c.scan(ctx, scanOptions{})
		if err != nil {
			return err
		}
		if err := c.stage(ctx, newStageChanges(scan)); err != nil {
			return err
		}
	}

	// Run the hooks, which can change the index and the message.
	verify := !args.has("--no-verify")
	if verify {
		if err := c.runHook(ctx, "pre-commit"); err != nil {
			return err
		}
	}
	if args.has("--signoff") {
		message = signOff(message, req.GetCommitter())
	}
	req.Message, err = c.runMessageHooks(ctx, message, verify)
	if err != nil {
		return err
	}
	if req.GetMessage() == "" {
		return &exitError{code: exitFailure, message: "Aborting commit due to empty commit message."}
	}

	// Show the status instead when there is nothing to commit.
	if !req.GetAllowEmpty() {
		staged, err := c.co.stagedChanges(ctx, "")
		if err != nil {
			return err
		}
		if len(staged) == 0 {
			return c.nothingToCommit(ctx)
		}
	}

	// Commit. A failing post-commit hook cannot undo it.
	resp, err := c.co.worktree.CommitFiles(ctx, req)
	if err != nil {
		return err
	}
	if err := c.runHook(ctx, "post-commit"); err != nil {
		c.errorln("warning: the post-commit hook failed")
	}
	if args.has("--quiet") {
		return nil
	}
	return c.printCommit(ctx, h, req, resp)
}

// commitMessage returns the message that the arguments give.
func (c *command) commitMessage(args *arguments) (string, error) {
	// Join the paragraphs of several -m options.
	var paragraphs []string
	for _, opt := range args.options {
		if opt.name == "--message" {
			paragraphs = append(paragraphs, opt.value)
		}
	}
	file, hasFile := args.last("--file")
	switch {
	case hasFile && len(paragraphs) != 0:
		return "", fatalf("options '-m' and '-F' cannot be used together")
	case !hasFile && len(paragraphs) == 0:
		return "", refusef("git commit opens no editor in a Spacewave checkout; give the message with -m or -F")
	case !hasFile:
		return cleanMessage(strings.Join(paragraphs, "\n\n")), nil
	}

	// Read the message from a file or the standard input.
	var content []byte
	var err error
	if file == "-" {
		content, err = io.ReadAll(c.Stdin)
	} else {
		content, err = os.ReadFile(c.abs(file)) //nolint:gosec // the user names the file.
	}
	if err != nil {
		return "", fatalf("could not read log file '%s': %s", file, err.Error())
	}
	return cleanMessage(string(content)), nil
}

// cleanMessage removes the trailing spaces of each line, repeated empty lines,
// and the empty lines at both ends.
func cleanMessage(message string) string {
	var lines []string
	for line := range strings.SplitSeq(message, "\n") {
		line = strings.TrimRight(line, " \t\r\v\f")
		if line == "" && (len(lines) == 0 || lines[len(lines)-1] == "") {
			continue
		}
		lines = append(lines, line)
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n")
}

// signOff adds the trailer of the committer to a message that does not end with
// it.
func signOff(message string, committer *s4wave_git.CommitSignature) string {
	// Look at the last line.
	trailer := "Signed-off-by: " + committer.GetName() + " <" + committer.GetEmail() + ">"
	lines := strings.Split(message, "\n")
	if lines[len(lines)-1] == trailer {
		return message
	}

	// Join a last paragraph that holds only trailers.
	start := len(lines)
	for start > 0 && isTrailer(lines[start-1]) {
		start--
	}
	if start < len(lines) && start > 0 && lines[start-1] == "" {
		return message + "\n" + trailer
	}
	return message + "\n\n" + trailer
}

// isTrailer reports whether a line has the form of a trailer.
func isTrailer(line string) bool {
	token, _, ok := strings.Cut(line, ": ")
	return ok && token != "" && !strings.ContainsAny(token, " \t")
}

// commitRequest returns the request with the identities of the arguments.
func (c *command) commitRequest(args *arguments) (*s4wave_git.CommitFilesRequest, error) {
	// Identify the author and the committer.
	now := time.Now()
	committer, err := c.identity("committer", now)
	if err != nil {
		return nil, err
	}
	author, err := c.identity("author", now)
	if err != nil {
		return nil, err
	}

	// Apply the arguments, which override the author only.
	if value, ok := args.last("--author"); ok {
		author.Name, author.Email, err = parseAuthor(value)
		if err != nil {
			return nil, err
		}
	}
	if value, ok := args.last("--date"); ok {
		when, err := parseDate(value)
		if err != nil {
			return nil, err
		}
		setTime(author, when)
	}
	return &s4wave_git.CommitFilesRequest{
		AuthorName:      author.GetName(),
		AuthorEmail:     author.GetEmail(),
		AuthorTimestamp: author.GetTimestamp(),
		AuthorTzOffset:  author.GetTzOffset(),
		Committer:       committer,
		AllowEmpty:      args.has("--allow-empty"),
	}, nil
}

// nothingToCommit prints the status that explains why there is no commit.
func (c *command) nothingToCommit(ctx context.Context) error {
	status, err := c.readStatus(ctx, scanOptions{untracked: untrackedNormal})
	if err != nil {
		return err
	}
	c.printStatus(status)
	return &exitError{code: exitFailure}
}

// printCommit prints the new commit and its size.
func (c *command) printCommit(ctx context.Context, h *head, req *s4wave_git.CommitFilesRequest, resp *s4wave_git.CommitFilesResponse) error {
	// Name the commit.
	where := h.branch()
	if where == "" {
		where = "detached HEAD"
	}
	if h.commit == "" {
		where += " (root-commit)"
	}
	subject, _ := splitMessage(req.GetMessage())
	c.printf("[%s %s] %s\n", where, shortHash(resp.GetCommitHash()), subject)

	// Count the lines it changes.
	changes, err := c.co.treeChanges(ctx, h.commit, resp.GetCommitHash())
	if err != nil {
		return err
	}
	var stats []fileStat
	if err := c.eachDiff(ctx, &diffSource{changes: changes}, func(file *fileDiff) error {
		stats = append(stats, file.stat())
		return nil
	}); err != nil {
		return err
	}
	c.printStatTotal(stats)

	// List the files that it adds and deletes.
	for _, change := range changes {
		switch {
		case change.GetOldHash() == "":
			c.printf(" create mode %06o %s\n", change.GetNewMode(), c.quotePlain(change.GetPath()))
		case change.GetNewHash() == "":
			c.printf(" delete mode %06o %s\n", change.GetOldMode(), c.quotePlain(change.GetPath()))
		}
	}
	return nil
}
