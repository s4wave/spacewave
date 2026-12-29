//go:build !js

package devtool

import (
	"sync"

	bldr_sandbox "github.com/s4wave/spacewave/bldr/sandbox"
	"github.com/sirupsen/logrus"
)

// sandboxLogHook captures bounded structured log entries emitted during
// RunSandboxBuild for inclusion in the deterministic /out bundle.
type sandboxLogHook struct {
	// maxEntries caps the number of stored log entries.
	maxEntries int
	// maxMessageBytes caps the byte length of each stored log message.
	maxMessageBytes int

	// mtx guards entries.
	mtx sync.Mutex
	// entries stores captured structured build logs in emission order.
	entries []*bldr_sandbox.SandboxBuildLog
}

// newSandboxLogHook constructs a bounded log collector hook.
func newSandboxLogHook(maxEntries, maxMessageBytes int) *sandboxLogHook {
	return &sandboxLogHook{
		maxEntries:      maxEntries,
		maxMessageBytes: maxMessageBytes,
	}
}

// Levels returns all logrus levels captured into the sandbox build log.
func (h *sandboxLogHook) Levels() []logrus.Level {
	return []logrus.Level{
		logrus.ErrorLevel,
		logrus.WarnLevel,
		logrus.InfoLevel,
		logrus.DebugLevel,
	}
}

// Fire records one logrus entry within the configured count and length bounds.
func (h *sandboxLogHook) Fire(entry *logrus.Entry) error {
	// Guard against nil entries and enforce the entry count ceiling.
	if entry == nil {
		return nil
	}
	msg := entry.Message
	if len(msg) > h.maxMessageBytes {
		msg = msg[:h.maxMessageBytes]
	}

	// Append the bounded entry under the mutex.
	h.mtx.Lock()
	defer h.mtx.Unlock()
	if len(h.entries) >= h.maxEntries {
		return nil
	}
	h.entries = append(h.entries, &bldr_sandbox.SandboxBuildLog{
		Level:   entry.Level.String(),
		Message: msg,
	})
	return nil
}

// Snapshot returns a cloned slice of all captured log entries.
func (h *sandboxLogHook) Snapshot() []*bldr_sandbox.SandboxBuildLog {
	// Clone all captured log entries under the mutex.
	h.mtx.Lock()
	defer h.mtx.Unlock()
	out := make([]*bldr_sandbox.SandboxBuildLog, len(h.entries))
	for i, e := range h.entries {
		out[i] = e.CloneVT()
	}
	return out
}

// _ is a type assertion
var _ logrus.Hook = (*sandboxLogHook)(nil)
