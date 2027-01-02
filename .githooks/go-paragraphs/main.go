// Command go-paragraphs checks that staged Go changes keep function bodies in
// code paragraphs.
//
// A function body of five or more top-level statements is a sequence of
// actions. Each action is a paragraph that begins with a purpose comment and
// follows exactly one blank line, and no paragraph exceeds eight statements. The
// check reads the staged blobs and reports only functions with a changed line of
// their own, so touching a legacy function brings that function up to shape
// without demanding a repository-wide cleanup. In a merge, a changed line is one
// that differs from every parent, so the merge answers only for its
// resolutions. Function literals are checked
// separately from the function that declares them. Generated files and test
// files are omitted.
//
// It exits with status 1 when it reports a violation.
package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

const (
	// minStatements is the top-level statement count at which a function body
	// is a sequence of actions instead of one condensed action.
	minStatements = 5
	// maxStatements is the largest paragraph that can be one action.
	maxStatements = 8
)

// hunkHeader matches the new-file range of a unified diff hunk.
var hunkHeader = regexp.MustCompile(`^@@ -\S+ \+(\d+)(?:,(\d+))? @@`)

func main() {
	// List the staged non-test Go files that a commit adds or modifies.
	names, err := git("diff", "--cached", "-M", "--name-only", "-z", "--diff-filter=ACMR", "--", "*.go", ":!*_test.go")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	// Read the commits a merge in progress brings in.
	merged, err := mergeHeads()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	// Check each file's staged contents against its changed lines.
	failed := false
	sources := make(renameSources)
	for name := range strings.SplitSeq(names, "\x00") {
		if name == "" {
			continue
		}
		problems, err := checkFile(name, merged, sources)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		for _, problem := range problems {
			fmt.Fprintf(os.Stderr, "%s:%s\n", name, problem)
			failed = true
		}
	}
	if failed {
		fmt.Fprintln(os.Stderr, "Go function bodies you changed need code paragraphs: "+
			"a purpose comment above each action and one blank line between actions (see AGENTS.md).")
		os.Exit(1)
	}
}

// git runs a git command and returns its standard output. GO_PARAGRAPHS_INDEX,
// when set, names the index it reads, such as the temporary one git commit -a
// records. The hook passes it under its own name so that GIT_INDEX_FILE never
// reaches a git that go run starts in another repository.
func git(args ...string) (string, error) {
	// Run git with its output captured.
	var stdout, stderr bytes.Buffer
	cmd := exec.Command("git", args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if index := os.Getenv("GO_PARAGRAPHS_INDEX"); index != "" {
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+index)
	}
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, stderr.String())
	}

	return stdout.String(), nil
}

// mergeHeads returns the commits a merge in progress brings in, or nil outside
// a merge.
func mergeHeads() ([]string, error) {
	// Find MERGE_HEAD, which lists one commit per line.
	path, err := git("rev-parse", "--git-path", "MERGE_HEAD")
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(strings.TrimSpace(path))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(b)), nil
}

// checkFile returns the line-prefixed violations in the changed functions of
// one staged file, where merged lists the commits a merge brings in and sources
// caches the renames the commit stages.
func checkFile(name string, merged []string, sources renameSources) ([]string, error) {
	// Read the staged blob and the lines the commit changes in it.
	blob, err := git("show", ":"+name)
	if err != nil {
		return nil, err
	}
	changed, err := changedLines(name, merged, sources)
	if err != nil {
		return nil, err
	}

	// A file that does not parse is left to the compiler.
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, blob, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil || ast.IsGenerated(file) {
		return nil, nil
	}

	// Index comment groups by the line they end on to find each purpose comment.
	endingAt := make(map[int]*ast.CommentGroup, len(file.Comments))
	for _, group := range file.Comments {
		endingAt[fset.Position(group.End()).Line] = group
	}

	// Collect the function bodies in source order.
	var bodies []*ast.BlockStmt
	ast.Inspect(file, func(node ast.Node) bool {
		switch fn := node.(type) {
		case *ast.FuncDecl:
			if fn.Body != nil {
				bodies = append(bodies, fn.Body)
			}
		case *ast.FuncLit:
			bodies = append(bodies, fn.Body)
		}
		return true
	})

	// Check every body that has a changed line of its own.
	var problems []string
	for i, body := range bodies {
		if ownsChange(fset, bodies[i:], changed) {
			problems = append(problems, checkBody(fset, endingAt, body)...)
		}
	}
	return problems, nil
}

// changedLines returns the new-file line numbers the staged file adds or
// modifies against HEAD and against every commit in merged. A line taken
// unchanged from any parent is that parent's change, not the commit's.
func changedLines(name string, merged []string, sources renameSources) (map[int]bool, error) {
	// Mark the lines that differ from HEAD.
	changed, err := diffLines(name, "", sources)
	if err != nil {
		return nil, err
	}

	// Keep only the lines that also differ from each merged commit.
	for _, rev := range merged {
		other, err := diffLines(name, rev, sources)
		if err != nil {
			return nil, err
		}
		for n := range changed {
			if !other[n] {
				delete(changed, n)
			}
		}
	}
	return changed, nil
}

// renameSources maps each revision to the old path of every file the index
// renames relative to that revision, keyed by the new path. An empty revision
// is HEAD, left unnamed because the first commit of a repository has none.
type renameSources map[string]map[string]string

// source returns the path name had in rev when the index renames it, or an
// empty string.
func (r renameSources) source(name, rev string) (string, error) {
	// Answer from the renames already read for rev.
	if renames, ok := r[rev]; ok {
		return renames[name], nil
	}

	// List the renames as a status, an old path and a new path each.
	args := []string{"diff", "--cached", "-M", "--name-status", "-z", "--diff-filter=R"}
	if rev != "" {
		args = append(args, rev)
	}
	out, err := git(append(args, "--", "*.go")...)
	if err != nil {
		return "", err
	}

	// Index the old paths by new path and keep them for the next file.
	renames := make(map[string]string)
	fields := strings.Split(out, "\x00")
	for ; len(fields) >= 3; fields = fields[3:] {
		renames[fields[2]] = fields[1]
	}
	r[rev] = renames
	return renames[name], nil
}

// diffLines returns the new-file line numbers of the staged diff of name
// against rev, or against HEAD when rev is empty. A file the index renames is
// compared with its old path, so its unchanged lines stay unchanged.
func diffLines(name, rev string, sources renameSources) (map[int]bool, error) {
	// Name both sides of a rename, or git reports the whole file as added.
	paths := []string{"--", name}
	source, err := sources.source(name, rev)
	if err != nil {
		return nil, err
	}
	if source != "" {
		paths = append(paths, source)
	}

	// Read the staged diff without context lines.
	args := []string{"diff", "--cached", "-M", "-U0", "--no-color"}
	if rev != "" {
		args = append(args, rev)
	}
	diff, err := git(append(args, paths...)...)
	if err != nil {
		return nil, err
	}

	// Mark the new-file range of every hunk.
	changed := make(map[int]bool)
	for line := range strings.SplitSeq(diff, "\n") {
		match := hunkHeader.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		first, _ := strconv.Atoi(match[1])
		count := 1
		if match[2] != "" {
			count, _ = strconv.Atoi(match[2])
		}
		for n := first; n < first+count; n++ {
			changed[n] = true
		}
	}
	return changed, nil
}

// ownsChange reports whether a changed line lies in the first of bodies and
// outside every function literal nested in it. The bodies are in source order,
// so the nested literals directly follow the first body.
func ownsChange(fset *token.FileSet, bodies []*ast.BlockStmt, changed map[int]bool) bool {
	// Check the lines before each nested literal, then step over it.
	body := bodies[0]
	line := fset.Position(body.Pos()).Line
	for _, nested := range bodies[1:] {
		if nested.Pos() >= body.End() {
			break
		}
		if anyChanged(changed, line, fset.Position(nested.Pos()).Line) {
			return true
		}
		line = max(line, fset.Position(nested.End()).Line+1)
	}
	return anyChanged(changed, line, fset.Position(body.End()).Line+1)
}

// anyChanged reports whether changed holds a line from first up to but not
// including end.
func anyChanged(changed map[int]bool, first, end int) bool {
	for line := first; line < end; line++ {
		if changed[line] {
			return true
		}
	}
	return false
}

// checkBody returns the paragraph violations of one function body.
func checkBody(fset *token.FileSet, endingAt map[int]*ast.CommentGroup, body *ast.BlockStmt) []string {
	// A condensed function is one paragraph under its declaration comment.
	if len(body.List) < minStatements {
		return nil
	}

	// Walk the statements, closing a paragraph at each blank line.
	var problems []string
	var paragraph []ast.Stmt
	var purpose *ast.CommentGroup
	prevEnd := fset.Position(body.Lbrace).Line
	flush := func() {
		problems = append(problems, checkParagraph(fset, paragraph, purpose)...)
		paragraph = nil
	}
	for _, stmt := range body.List {
		// A purpose comment ends directly above its statement and starts below the previous one.
		stmtLine := fset.Position(stmt.Pos()).Line
		leading := endingAt[stmtLine-1]
		if leading != nil && fset.Position(leading.Pos()).Line <= prevEnd {
			leading = nil
		}
		unitLine := stmtLine
		if leading != nil {
			unitLine = fset.Position(leading.Pos()).Line
		}

		// A blank line before the unit starts a paragraph. A purpose comment
		// without one is misplaced.
		if unitLine > prevEnd+1 || len(paragraph) == 0 {
			flush()
			purpose = leading
		} else if leading != nil && !isInlineMarker(leading) {
			problems = append(problems, fmt.Sprintf("%d: purpose comment must follow a blank line that ends the previous paragraph", fset.Position(leading.Pos()).Line))
		}
		paragraph = append(paragraph, stmt)
		prevEnd = fset.Position(stmt.End()).Line
	}
	flush()
	return problems
}

// checkParagraph returns the violations of a paragraph with no purpose comment
// or too many statements.
func checkParagraph(fset *token.FileSet, paragraph []ast.Stmt, purpose *ast.CommentGroup) []string {
	// An empty paragraph has nothing to check.
	if len(paragraph) == 0 {
		return nil
	}

	// Locate the paragraph by its first statement.
	line := fset.Position(paragraph[0].Pos()).Line

	// A lone return completes the action before it and needs no outline entry.
	var problems []string
	_, isReturn := paragraph[0].(*ast.ReturnStmt)
	if purpose == nil && (len(paragraph) != 1 || !isReturn) {
		problems = append(problems, fmt.Sprintf("%d: code paragraph needs a purpose comment directly above it", line))
	}
	if len(paragraph) > maxStatements {
		problems = append(problems, fmt.Sprintf("%d: code paragraph has %d statements; split it into separate commented actions", line, len(paragraph)))
	}
	return problems
}

// isInlineMarker reports whether a comment is a TODO or XXX marker, which
// annotates a statement instead of introducing a paragraph.
func isInlineMarker(group *ast.CommentGroup) bool {
	text := strings.TrimSpace(group.Text())
	return strings.HasPrefix(text, "TODO:") || strings.HasPrefix(text, "XXX:")
}
