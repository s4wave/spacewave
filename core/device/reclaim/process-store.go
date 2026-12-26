//go:build !js

package device_reclaim

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
)

const (
	// processRecordsDirName holds per-process-group ownership records under a
	// user config or daemon state directory.
	processRecordsDirName = "host-reclaim-procs"
)

// DefaultProcessStoreDir returns the per-user directory holding tracked process
// group records beside the per-user hold file.
func DefaultProcessStoreDir() string {
	return filepath.Join(filepath.Dir(DefaultHoldPath()), processRecordsDirName)
}

// ProcessStore persists Spacewave-owned process group records on local disk so
// reclaim can stop them even after a daemon crash.
type ProcessStore struct {
	// dir is the local directory storing one JSON record per process group.
	dir string
}

// NewProcessStore constructs a ProcessStore rooted at dir.
func NewProcessStore(dir string) *ProcessStore {
	if strings.TrimSpace(dir) == "" {
		dir = DefaultProcessStoreDir()
	}
	return &ProcessStore{dir: filepath.Clean(dir)}
}

// Dir returns the store's backing directory.
func (s *ProcessStore) Dir() string {
	return s.dir
}

// recordPath returns the deterministic file path for one process record.
func (s *ProcessStore) recordPath(owner string, pid int) string {
	safeOwner := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, strings.TrimSpace(owner))
	if safeOwner == "" {
		safeOwner = "work"
	}
	return filepath.Join(s.dir, safeOwner+"-"+strconv.Itoa(pid)+".json")
}

// Record atomically writes rec to disk before the child process is released to
// execute work.
func (s *ProcessStore) Record(rec ProcessRecord) error {
	// Stamp RecordedAt if omitted and ensure the store directory exists.
	if rec.PID <= 0 || rec.PGID <= 0 {
		return errors.New("process record requires positive pid and pgid")
	}
	if rec.RecordedAt == "" {
		rec.RecordedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return errors.Wrap(err, "create process record directory")
	}

	// Serialize the record and create a sibling temporary file.
	data, err := rec.MarshalJSON()
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, ".proc-*.tmp")
	if err != nil {
		return errors.Wrap(err, "create temp process record")
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	// Write, close, and atomically rename the temporary record into place.
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return errors.Wrap(err, "write temp process record")
	}
	if err := tmp.Close(); err != nil {
		return errors.Wrap(err, "close temp process record")
	}
	if err := os.Rename(tmpPath, s.recordPath(rec.Owner, rec.PID)); err != nil {
		return errors.Wrap(err, "rename process record")
	}
	cleanup = false
	return nil
}

// Remove deletes the persisted record for (owner, pid) once the process exits.
func (s *ProcessStore) Remove(owner string, pid int) error {
	err := os.Remove(s.recordPath(owner, pid))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// List reads all persisted process records currently in the store.
func (s *ProcessStore) List() ([]ProcessRecord, error) {
	// An absent directory means no process groups are currently recorded.
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	records := make([]ProcessRecord, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.dir, entry.Name()))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		rec, err := UnmarshalProcessRecord(data)
		if err != nil {
			continue
		}
		records = append(records, rec)
	}
	return records, nil
}

// StartGate synchronizes process startup with record persistence so a child
// never runs work before its ProcessRecord is durably saved on disk. If the
// parent dies before calling Release, the child sees EOF on ChildRead and exits.
type StartGate struct {
	// ChildRead is passed to the child process; it blocks until 1 byte arrives.
	ChildRead *os.File
	// parentWrite is held by the parent until Record succeeds.
	parentWrite *os.File
}

// PrepareStartGate creates a pipe-backed StartGate.
func PrepareStartGate() (*StartGate, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, errors.Wrap(err, "create start gate pipe")
	}
	return &StartGate{ChildRead: r, parentWrite: w}, nil
}

// SaveAndRelease persists rec into store and only then signals the child to
// proceed. On error it closes the gate without signaling so the child exits.
func (g *StartGate) SaveAndRelease(store *ProcessStore, rec ProcessRecord) error {
	defer func() {
		if g.parentWrite != nil {
			_ = g.parentWrite.Close()
			g.parentWrite = nil
		}
	}()
	if err := store.Record(rec); err != nil {
		return err
	}
	if g.parentWrite != nil {
		if _, err := g.parentWrite.Write([]byte{1}); err != nil {
			return errors.Wrap(err, "release start gate")
		}
	}
	return nil
}

// Abort closes the gate without sending the go-ahead byte so the child exits.
func (g *StartGate) Abort() {
	if g.parentWrite != nil {
		_ = g.parentWrite.Close()
		g.parentWrite = nil
	}
	if g.ChildRead != nil {
		_ = g.ChildRead.Close()
		g.ChildRead = nil
	}
}
