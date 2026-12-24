//go:build !js

package git_cli

import (
	"context"
	"strconv"
	"strings"
	"time"

	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

const (
	// logPage is how many commits one call returns.
	logPage = 1000
	// logDate is the format Git prints dates in.
	logDate = "Mon Jan 2 15:04:05 2006 -0700"
	// isoDate is the format of --date=iso.
	isoDate = "2006-01-02 15:04:05 -0700"
	// mediumFormat prints the author, the date and the whole message.
	mediumFormat = "medium"
	// onelineFormat prints one line for each commit.
	onelineFormat = "oneline"
)

// logOptions are the options of git log.
var logOptions = options{
	"-n --max-count":      needsArg,
	"--skip":              needsArg,
	"--oneline":           noArg,
	"--pretty --format":   mayArg,
	"--abbrev-commit":     noArg,
	"--no-decorate":       noArg,
	"--no-color":          noArg,
	"--no-show-signature": noArg,
	"--no-patch -s":       noArg,
}

// logRange is the commits that git log prints.
type logRange struct {
	// from is the commit to start at.
	from string
	// since is a commit whose history is left out, or empty.
	since string
	// skip is how many commits to leave out first.
	skip int
	// limit is how many commits to print, or negative for all of them.
	limit int
}

// log runs git log.
func (c *command) log(ctx context.Context) error {
	// Read -<number> as a limit before parsing the other options.
	given := make([]string, 0, len(c.args))
	for i, arg := range c.args {
		if arg == "--" {
			given = append(given, c.args[i:]...)
			break
		}
		if n, ok := strings.CutPrefix(arg, "-"); ok && n != "" && strings.Trim(n, "0123456789") == "" {
			arg = "--max-count=" + n
		}
		given = append(given, arg)
	}
	args, err := logOptions.parse(given)
	if err != nil {
		return err
	}

	// Choose the format before printing anything.
	format := mediumFormat
	if args.has("--oneline") {
		format = onelineFormat
	}
	if value, ok := args.last("--format"); ok {
		format = value
	}
	printer, err := newLogPrinter(c, format, args.has("--abbrev-commit") || args.has("--oneline"))
	if err != nil {
		return err
	}

	// Find the commits. Without a connection the real Git does.
	if err := c.connect(ctx); err != nil {
		return c.orRealGit(err)
	}
	commits, err := c.logRange(ctx, args)
	if err != nil {
		return err
	}
	return c.printLog(ctx, commits, printer)
}

// logRange returns the commits that the arguments select.
func (c *command) logRange(ctx context.Context, args *arguments) (*logRange, error) {
	// Read the limits.
	out := &logRange{limit: -1}
	for name, target := range map[string]*int{"--max-count": &out.limit, "--skip": &out.skip} {
		if value, ok := args.last(name); ok {
			n, err := strconv.Atoi(value)
			if err != nil {
				return nil, fatalf("'%s': not an integer", value)
			}
			*target = n
		}
	}

	// The history of single files is left to the real Git.
	if len(args.args) > 1 || len(args.paths) != 0 {
		return nil, unsupportedError("log of several revisions or of paths")
	}
	rev := "HEAD"
	if len(args.args) == 1 {
		rev = args.args[0]
	}
	if strings.Contains(rev, "...") || strings.HasPrefix(rev, "^") {
		return nil, unsupportedError("range " + rev)
	}

	// Resolve the revision, or both ends of a range.
	h, err := c.co.readHead(ctx)
	if err != nil {
		return nil, err
	}
	if h.commit == "" && rev == "HEAD" {
		return nil, fatalf("your current branch '%s' does not have any commits yet", h.branch())
	}
	since, until, isRange := strings.Cut(rev, "..")
	if isRange {
		since, until = firstValue(since, "HEAD"), firstValue(until, "HEAD")
	} else {
		since, until = "", rev
	}

	// Find the commit at each end.
	if since != "" {
		resp, err := c.co.resolve(ctx, h, since)
		if err != nil {
			return nil, err
		}
		out.since = resp.GetCommitHash()
	}
	resp, err := c.co.resolve(ctx, h, until)
	if err != nil {
		if !isRange && c.isPath(rev) {
			return nil, unsupportedError("log of paths")
		}
		return nil, err
	}
	out.from = resp.GetCommitHash()
	return out, nil
}

// printLog prints the commits, newest first.
func (c *command) printLog(ctx context.Context, commits *logRange, printer *logPrinter) error {
	// Read page after page until the limit.
	offset, left := commits.skip, commits.limit
	for left != 0 {
		// Request no more than is needed.
		page := logPage
		if left > 0 {
			page = min(page, left)
		}
		resp, err := c.co.repo.Log(ctx, &s4wave_git.LogRequest{
			RefName:  commits.from,
			SinceRef: commits.since,
			Offset:   uint32(max(offset, 0)), //nolint:gosec // a repository has fewer commits.
			Limit:    uint32(page),           //nolint:gosec // at most logPage.
		})
		if err != nil {
			return err
		}
		for _, commit := range resp.GetCommits() {
			printer.print(commit)
		}

		// Stop at the last commit.
		if !resp.GetHasMore() {
			return nil
		}
		offset += page
		if left > 0 {
			left -= page
		}
	}
	return nil
}

// signature returns the name, email and time of the author or the committer.
func signature(commit *s4wave_git.CommitInfo, committer bool) (name, email string, when time.Time) {
	if sig := commit.GetCommitter(); committer && sig.GetName()+sig.GetEmail() != "" {
		zone := time.FixedZone("", int(sig.GetTzOffset()))
		return sig.GetName(), sig.GetEmail(), time.Unix(sig.GetTimestamp(), 0).In(zone)
	}
	zone := time.FixedZone("", int(commit.GetAuthorTzOffset()))
	return commit.GetAuthorName(), commit.GetAuthorEmail(), time.Unix(commit.GetAuthorTimestamp(), 0).In(zone)
}
