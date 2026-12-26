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

// processRecordsDirName holds per-process-group ownership records under a
// user config or daemon state directory.
const processRecordsDirName = "host-reclaim-procs"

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

// recordName returns the deterministic file name of one process record.
func recordName(owner string, pid int) string {
	// Keep only characters that are safe in a file name.
	safeOwner := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, strings.TrimSpace(owner))

	// Name a record without an owner after its work.
	if safeOwner == "" {
		safeOwner = "work"
	}
	return safeOwner + "-" + strconv.Itoa(pid) + ".json"
}

// Record durably writes rec before the child process is released to execute
// work. It refuses a record that does not prove whose process group it names.
func (s *ProcessStore) Record(rec ProcessRecord) error {
	// Validate the record and stamp RecordedAt if omitted.
	if err := rec.Validate(); err != nil {
		return err
	}
	if rec.RecordedAt == "" {
		rec.RecordedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}

	// Replace the record's file.
	data, err := rec.MarshalJSON()
	if err != nil {
		return err
	}
	return errors.Wrap(writeFileAtomic(filepath.Join(s.dir, recordName(rec.Owner, rec.PID)), data), "write process record")
}

// Remove deletes the persisted record for (owner, pid) once the process exits.
func (s *ProcessStore) Remove(owner string, pid int) error {
	err := os.Remove(filepath.Join(s.dir, recordName(owner, pid)))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// List reads the persisted process records. It returns each record that it
// cannot read or that proves nothing as unaccounted, since its process group
// may still run.
func (s *ProcessStore) List() ([]ProcessRecord, []UnaccountedRecord, error) {
	// An absent directory means no process groups are currently recorded.
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, errors.Wrap(err, "list process records")
	}

	// Read each record, skipping one that its owner removed meanwhile.
	records := make([]ProcessRecord, 0, len(entries))
	var unaccounted []UnaccountedRecord
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.dir, entry.Name()))
		if os.IsNotExist(err) {
			continue
		}
		var rec ProcessRecord
		if err == nil {
			rec, err = UnmarshalProcessRecord(data)
		}
		if err != nil {
			unaccounted = append(unaccounted, UnaccountedRecord{Name: entry.Name(), Reason: err.Error()})
			continue
		}
		records = append(records, rec)
	}
	return records, unaccounted, nil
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
// Call it after starting the child, which holds its own copy of ChildRead: it
// closes both ends in this process.
func (g *StartGate) SaveAndRelease(store *ProcessStore, rec ProcessRecord) error {
	// Close both ends on every path.
	defer g.Abort()
	if g.parentWrite == nil {
		return errors.New("start gate is closed")
	}

	// Save the record before the child may run.
	if err := store.Record(rec); err != nil {
		return err
	}
	_, err := g.parentWrite.Write([]byte{1})
	return errors.Wrap(err, "release start gate")
}

// Abort closes the gate without sending the go-ahead byte so the child exits.
// It does nothing to a gate that is closed.
func (g *StartGate) Abort() {
	// Close the parent's end, which the child reads as EOF.
	if g.parentWrite != nil {
		_ = g.parentWrite.Close()
		g.parentWrite = nil
	}

	// Close this process's copy of the child's end.
	if g.ChildRead != nil {
		_ = g.ChildRead.Close()
		g.ChildRead = nil
	}
}
