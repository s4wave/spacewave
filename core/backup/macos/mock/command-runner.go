// Package backup_macos_mock provides a thread-safe CommandRunner test double
// shared across macOS backup adapter test suites.
package backup_macos_mock

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"sync"

	"github.com/pkg/errors"
	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
)

// Handler handles one mocked CommandRunner.Run invocation.
type Handler func(ctx context.Context, req backup_macos.CommandRequest) (backup_macos.CommandResult, error)

// CommandRunner is a thread-safe backup_macos.CommandRunner double for unit tests.
type CommandRunner struct {
	// mtx guards paths, handlers, defaultHandler, and calls.
	mtx sync.Mutex
	// paths maps executable names to resolved binary paths.
	paths map[string]string
	// handlers maps exact command strings or executable names to queued handlers.
	handlers map[string][]Handler
	// defaultHandler handles any command without a specific registered handler.
	defaultHandler Handler
	// calls records every Run invocation in call order.
	calls []backup_macos.CommandRequest
}

// NewCommandRunner constructs a CommandRunner with optional available binaries on PATH.
func NewCommandRunner(bins ...string) *CommandRunner {
	paths := make(map[string]string, len(bins))
	for _, bin := range bins {
		paths[bin] = "/usr/bin/" + bin
	}
	return &CommandRunner{
		paths:    paths,
		handlers: make(map[string][]Handler),
	}
}

// OnCommand registers fn for an exact "name arg1 arg2..." key or executable name.
func (m *CommandRunner) OnCommand(key string, fn Handler) {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	m.handlers[key] = append(m.handlers[key], fn)
}

// SetDefault sets the fallback handler invoked when no specific command key matches.
func (m *CommandRunner) SetDefault(fn Handler) {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	m.defaultHandler = fn
}

// Run records req and dispatches it to the most specific registered handler.
func (m *CommandRunner) Run(ctx context.Context, req backup_macos.CommandRequest) (backup_macos.CommandResult, error) {
	// Snapshot the request and select a matching handler under the mutex.
	m.mtx.Lock()
	recorded := backup_macos.CommandRequest{
		Name:  req.Name,
		Args:  slices.Clone(req.Args),
		Env:   slices.Clone(req.Env),
		Stdin: slices.Clone(req.Stdin),
		Dir:   req.Dir,
	}
	m.calls = append(m.calls, recorded)

	// Prefer exact "name args..." match before falling back to command name or default.
	exactKey := strings.TrimSpace(req.Name + " " + strings.Join(req.Args, " "))
	var handler Handler
	if list := m.handlers[exactKey]; len(list) > 0 {
		handler = list[0]
		if len(list) > 1 {
			m.handlers[exactKey] = list[1:]
		}
	} else if list := m.handlers[req.Name]; len(list) > 0 {
		handler = list[0]
		if len(list) > 1 {
			m.handlers[req.Name] = list[1:]
		}
	} else {
		handler = m.defaultHandler
	}
	m.mtx.Unlock()

	// Execute the chosen handler outside the lock.
	if handler == nil {
		return backup_macos.CommandResult{ExitCode: 1}, errors.Errorf("unexpected mock command: %s", exactKey)
	}
	return handler(ctx, recorded)
}

// LookPath resolves file from the mock binary table.
func (m *CommandRunner) LookPath(file string) (string, error) {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	if p, ok := m.paths[file]; ok {
		return p, nil
	}
	return "", &exec.Error{Name: file, Err: exec.ErrNotFound}
}

// RecordedCalls returns a copy of all CommandRequests observed by Run.
func (m *CommandRunner) RecordedCalls() []backup_macos.CommandRequest {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	return slices.Clone(m.calls)
}

// ResetCalls clears the recorded call log.
func (m *CommandRunner) ResetCalls() {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	m.calls = nil
}

// CountByName returns how many recorded calls executed binary name.
func (m *CommandRunner) CountByName(name string) int {
	// Count recorded calls matching executable name under the mutex.
	m.mtx.Lock()
	defer m.mtx.Unlock()
	count := 0
	for _, call := range m.calls {
		if call.Name == name {
			count++
		}
	}
	return count
}

// _ is a type assertion
var _ backup_macos.CommandRunner = ((*CommandRunner)(nil))
