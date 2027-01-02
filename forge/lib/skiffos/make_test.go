//go:build unix

package forge_lib_skiffos

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

// TestRunMakeKillsGroup checks a canceled build leaves no process that
// ignores SIGTERM behind.
func TestRunMakeKillsGroup(t *testing.T) {
	// Stand in for make with a script whose child ignores SIGTERM.
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "pid")
	script := "#!/bin/sh\n" +
		"sh -c 'trap \"\" TERM; echo $$ > \"" + pidPath + ".tmp\"; mv \"" + pidPath + ".tmp\" \"" + pidPath + "\"; while :; do sleep 1; done' &\n" +
		"wait\n"
	if err := os.WriteFile(filepath.Join(dir, "make"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	// Cancel the build once the child runs.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runMake(ctx, dir, filepath.Join(dir, "log"), nil, "compile") }()
	var pid int
	for deadline := time.Now().Add(10 * time.Second); pid == 0; time.Sleep(10 * time.Millisecond) {
		if data, err := os.ReadFile(pidPath); err == nil {
			if pid, err = strconv.Atoi(strings.TrimSpace(string(data))); err != nil {
				t.Fatal(err)
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the build's child did not start")
		}
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	cancel()
	if err := <-done; err == nil {
		t.Fatal("a canceled build succeeded")
	}

	// The child ends. Its group empties once init reaps it.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) || isZombie(pid) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the build's child outlived the canceled build")
		}
	}
}

// isZombie reports whether pid has exited and waits to be reaped, where /proc
// tells.
func isZombie(pid int) bool {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	return err == nil && strings.Contains(string(data), ") Z ")
}

// TestReadLogTailKeepsUTF8 checks the log tail does not start inside a
// character.
func TestReadLogTailKeepsUTF8(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := os.WriteFile(path, []byte(strings.Repeat("☃", logTailBytes)+"end"), 0o644); err != nil {
		t.Fatal(err)
	}
	if tail := readLogTail(path); !utf8.ValidString(tail) || !strings.HasSuffix(tail, "☃end") {
		t.Fatalf("read %q", tail)
	}
}
