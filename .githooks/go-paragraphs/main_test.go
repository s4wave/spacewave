package main

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// legacyFunc is a function body the paragraph rule rejects.
const legacyFunc = `func legacy() int {
	a := 1
	b := 2
	c := 3
	d := 4
	return a + b + c + d
}
`

// TestRenameReportsOnlyChangedFunctions checks that a renamed legacy file
// answers only for the functions the commit edits.
func TestRenameReportsOnlyChangedFunctions(t *testing.T) {
	// Commit a legacy function among enough lines for git to follow a rename.
	newTestRepo(t)
	tail := "\nfunc tail() int {\n\treturn 1\n}\n"
	writeTestFile(t, "old.go", "package p\n\n"+legacyFunc+tail)
	runTestGit(t, "add", ".")
	runTestGit(t, "commit", "-qm", "base")

	// A pure rename changes no line.
	runTestGit(t, "mv", "old.go", "new.go")
	if problems := stagedProblems(t, "new.go"); len(problems) != 0 {
		t.Fatalf("pure rename reported %v", problems)
	}

	// An edit outside the legacy function still leaves it alone.
	writeTestFile(t, "new.go", "package p\n\n"+legacyFunc+strings.Replace(tail, "return 1", "return 2", 1))
	runTestGit(t, "add", ".")
	if problems := stagedProblems(t, "new.go"); len(problems) != 0 {
		t.Fatalf("rename with an unrelated edit reported %v", problems)
	}

	// An edit inside the legacy function brings it up to shape.
	writeTestFile(t, "new.go", "package p\n\n"+strings.Replace(legacyFunc, "d := 4", "d := 5", 1)+tail)
	runTestGit(t, "add", ".")
	if problems := stagedProblems(t, "new.go"); len(problems) == 0 {
		t.Fatal("edited legacy function was not reported")
	}
}

// TestFirstCommitReportsEveryFunction checks a repository that has no HEAD.
func TestFirstCommitReportsEveryFunction(t *testing.T) {
	newTestRepo(t)
	writeTestFile(t, "new.go", "package p\n\n"+legacyFunc)
	runTestGit(t, "add", ".")
	if problems := stagedProblems(t, "new.go"); len(problems) == 0 {
		t.Fatal("added legacy function was not reported")
	}
}

// TestNestedLiteralOwnsItsChange checks that a change inside a function literal
// does not make the enclosing function answer for its shape.
func TestNestedLiteralOwnsItsChange(t *testing.T) {
	// Commit a legacy function whose first statement is a literal.
	newTestRepo(t)
	src := "package p\n\n" + strings.Replace(legacyFunc, "a := 1", "a := func() int {\n\t\treturn 1\n\t}()", 1)
	writeTestFile(t, "a.go", src)
	runTestGit(t, "add", ".")
	runTestGit(t, "commit", "-qm", "base")

	// Change the literal alone.
	writeTestFile(t, "a.go", strings.Replace(src, "return 1", "return 2", 1))
	runTestGit(t, "add", ".")
	if problems := stagedProblems(t, "a.go"); len(problems) != 0 {
		t.Fatalf("change inside the literal reported %v", problems)
	}

	// Change a statement after the literal.
	writeTestFile(t, "a.go", strings.Replace(src, "d := 4", "d := 5", 1))
	runTestGit(t, "add", ".")
	if problems := stagedProblems(t, "a.go"); len(problems) == 0 {
		t.Fatal("change after the literal was not reported")
	}
}

// BenchmarkCheckFile measures one staged file whose every function is new.
func BenchmarkCheckFile(b *testing.B) {
	for _, n := range []int{500, 5000} {
		b.Run("funcs="+strconv.Itoa(n), func(b *testing.B) {
			// Stage a file of n small functions.
			newTestRepo(b)
			var src strings.Builder
			src.WriteString("package p\n")
			for i := range n {
				src.WriteString("\nfunc f" + strconv.Itoa(i) + "() int {\n\treturn 1\n}\n")
			}
			writeTestFile(b, "big.go", src.String())
			runTestGit(b, "add", ".")

			// Check it from the staged blob each time.
			for b.Loop() {
				if problems := stagedProblems(b, "big.go"); len(problems) != 0 {
					b.Fatalf("condensed functions reported %v", problems)
				}
			}
		})
	}
}

// stagedProblems returns the violations the hook finds in one staged file.
func stagedProblems(t testing.TB, name string) []string {
	t.Helper()
	problems, err := checkFile(name, nil, make(renameSources))
	if err != nil {
		t.Fatal(err)
	}
	return problems
}

// newTestRepo makes an empty git repository the working directory.
func newTestRepo(t testing.TB) {
	// Detach git from the repository and index a running hook names.
	t.Helper()
	for _, name := range []string{"GIT_DIR", "GIT_INDEX_FILE", "GIT_WORK_TREE", "GIT_PREFIX", "GO_PARAGRAPHS_INDEX"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}

	// Create the repository with an identity of its own.
	t.Chdir(t.TempDir())
	runTestGit(t, "init", "-q")
	runTestGit(t, "config", "user.name", "Hook Test")
	runTestGit(t, "config", "user.email", "hook-test@example.invalid")
	runTestGit(t, "config", "commit.gpgsign", "false")
}

// runTestGit runs one git command in the working directory.
func runTestGit(t testing.TB, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// writeTestFile writes one file in the working directory.
func writeTestFile(t testing.TB, name, content string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
