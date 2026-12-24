//go:build !js

// Package git_cli implements the Git command line for a checkout of a Spacewave
// Git worktree.
//
// The .git directory of such a checkout is a read-only projection of World
// objects. The commands that change the repository call the Git RPCs of the
// worktree, and status compares only the files that can have changed. Every
// command that only reads, and is not implemented here, runs in the real Git,
// which reads the projected .git directory.
package git_cli

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/pkg/errors"
)

// Env is the process environment of one Git command.
type Env struct {
	// Args are the arguments after the program name.
	Args []string
	// Dir is the absolute path of the working directory.
	Dir string
	// Environ are the environment variables in the form key=value.
	Environ []string
	// Stdin is the standard input.
	Stdin io.Reader
	// Stdout is the standard output.
	Stdout io.Writer
	// Stderr is the standard error.
	Stderr io.Writer
}

// command is one Git command being run.
type command struct {
	// Env is the process environment.
	*Env
	// startDir is the working directory before any -C option.
	startDir string
	// vars are the environment variables by name.
	vars map[string]string
	// globals are the options before the name of the command.
	globals []string
	// overrides are the values of the -c options.
	overrides []string
	// name is the name of the command.
	name string
	// args are the arguments of the command.
	args []string
	// config is the configuration in effect.
	config *gitConfig
	// co is the checkout that contains the working directory.
	co *checkout
}

// handler runs one command.
type handler func(c *command, ctx context.Context) error

// handlers maps the names of the implemented commands to their handlers.
var handlers = map[string]handler{
	"add":       (*command).add,
	"branch":    (*command).branch,
	"checkout":  (*command).checkout,
	"commit":    (*command).commit,
	"diff":      (*command).diff,
	"log":       (*command).log,
	"reset":     (*command).reset,
	"restore":   (*command).restore,
	"rev-parse": (*command).revParse,
	"stage":     (*command).add,
	"status":    (*command).status,
	"switch":    (*command).switchBranch,
}

// writers are the commands that change the repository and are not implemented.
// The real Git cannot run them either, because .git is read-only.
var writers = map[string]string{
	"am":           "",
	"bisect":       "",
	"cherry-pick":  "",
	"fetch":        "",
	"gc":           "",
	"merge":        "",
	"mv":           "move the file, then run git add",
	"notes":        "",
	"pull":         "",
	"rebase":       "",
	"revert":       "",
	"rm":           "delete the file, then run git add",
	"stash":        "commit to a branch instead",
	"submodule":    "",
	"update-index": "run git add",
	"update-ref":   "run git branch",
	"worktree":     "",
}

// Run runs one Git command and returns its exit code.
func Run(ctx context.Context, env *Env) int {
	// Run the command.
	c := &command{Env: env, startDir: env.Dir, vars: make(map[string]string, len(env.Environ))}
	for _, entry := range env.Environ {
		if key, value, ok := strings.Cut(entry, "="); ok {
			c.vars[key] = value
		}
	}
	err := c.run(ctx)
	if c.co != nil {
		c.co.release()
	}
	if err == nil {
		return 0
	}

	// Report the failure as Git does.
	var exit *exitError
	if !errors.As(err, &exit) {
		exit = &exitError{code: exitFatal, message: "fatal: " + err.Error()}
	}
	if exit.message != "" {
		c.errorln(exit.message)
	}
	return exit.code
}

// run parses the command line and runs the command.
func (c *command) run(ctx context.Context) error {
	// Read the global options. The real Git explains itself and any option that
	// selects another repository.
	if err := c.parseGlobals(); err != nil {
		if isUnsupported(err) {
			return c.runGit(ctx, err)
		}
		return err
	}
	if c.name == "version" {
		return c.version(ctx)
	}

	// Leave every other repository to the real Git.
	co, err := findCheckout(c.Dir)
	if err != nil {
		return err
	}
	if co == nil {
		return c.runGit(ctx, fatalf("not a git repository (or any of the parent directories): .git"))
	}
	c.co = co

	// Load the configuration, with the file of the repository over the user's.
	files := append(c.configFiles(), filepath.Join(co.gitDir(), "config"))
	c.config, err = loadConfig(files, c.configOverrides())
	if err != nil {
		return err
	}

	// Refuse the commands that cannot work, before Git fails half way.
	if hint, ok := writers[c.name]; ok {
		if hint != "" {
			hint = "; " + hint
		}
		return refusef("git %s is not supported in a Spacewave checkout%s", c.name, hint)
	}

	// Run the command here, or in the real Git when it reads something that is
	// not implemented.
	run, ok := handlers[c.name]
	if !ok {
		return c.runGit(ctx, unsupportedError("git "+c.name))
	}
	err = run(c, ctx)
	if isUnsupported(err) {
		return c.runGit(ctx, err)
	}
	return err
}

// parseGlobals reads the options before the name of the command.
func (c *command) parseGlobals() error {
	// Read each option.
	args := c.Args
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		// Read the options that take a value.
		arg := args[0]
		taken := 1
		if arg == "-C" || arg == "-c" {
			if len(args) < 2 {
				return &exitError{code: 129, message: "no value given for " + arg}
			}
			taken = 2
		}

		// Apply the option.
		switch arg {
		case "-C":
			c.Dir = c.abs(args[1])
		case "-c":
			c.overrides = append(c.overrides, args[1])
		case "--no-pager", "--no-optional-locks", "--no-replace-objects", "-P":
		case "--version", "-v":
			c.name = "version"
			return nil
		default:
			return unsupportedError(arg)
		}
		if arg != "-C" {
			c.globals = append(c.globals, args[:taken]...)
		}
		args = args[taken:]
	}

	// Another repository can also be selected by the environment.
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE"} {
		if c.vars[name] != "" {
			return unsupportedError(name)
		}
	}
	if len(args) == 0 {
		return unsupportedError("git without a command")
	}
	c.name, c.args = args[0], args[1:]
	return nil
}

// abs returns the absolute path of a path given on the command line.
func (c *command) abs(name string) string {
	if filepath.IsAbs(name) {
		return filepath.Clean(name)
	}
	return filepath.Join(c.Dir, name)
}

// printf writes to the standard output.
func (c *command) printf(format string, args ...any) {
	_, _ = fmt.Fprintf(c.Stdout, format, args...)
}

// println writes a line to the standard output.
func (c *command) println(line string) {
	_, _ = io.WriteString(c.Stdout, line+"\n")
}

// errorln writes a line to the standard error.
func (c *command) errorln(line string) {
	_, _ = io.WriteString(c.Stderr, strings.TrimSuffix(line, "\n")+"\n")
}
