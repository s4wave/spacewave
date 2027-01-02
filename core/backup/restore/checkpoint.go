package backup_restore

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
)

// CheckpointVersion is the persisted checkpoint schema version.
const CheckpointVersion = 1

// DefaultCheckpointFilename is the default restore checkpoint filename placed
// inside the target home directory (outside ~/.spacewave/).
const DefaultCheckpointFilename = ".spacewave-restore-state.json"

// Checkpoint records resumable per-stage and per-item progress for one Mac
// restore run. It intentionally stores zero secret payloads or credentials.
type Checkpoint struct {
	// Version is the persisted schema version.
	Version int
	// SnapshotID identifies the BackupSnapshot being restored.
	SnapshotID string
	// BackupSpaceID identifies the Personal Backup Space.
	BackupSpaceID string
	// MachineID identifies the backed-up machine.
	MachineID string
	// MachineName is the human-readable name of the backed-up machine.
	MachineName string
	// HomeDir is the canonical target home directory.
	HomeDir string
	// DisplacedBackupDir is the timestamped backup directory holding displaced dotfiles.
	DisplacedBackupDir string
	// Outcome is the last persisted overall restore outcome.
	Outcome Outcome
	// UpdatedUnixMs is when the checkpoint was last saved, in Unix milliseconds.
	UpdatedUnixMs int64
	// Stages holds per-stage progress keyed by StageID.
	Stages map[StageID]*StageCheckpoint
}

// NewCheckpoint initializes a fresh Checkpoint for snapshotID and homeDir.
func NewCheckpoint(snapshotID, backupSpaceID, machineID, machineName, homeDir, displacedBackupDir string, now time.Time) *Checkpoint {
	stages := make(map[StageID]*StageCheckpoint, len(AllStages()))
	for _, id := range AllStages() {
		stages[id] = &StageCheckpoint{Status: StageStatusPending}
	}
	return &Checkpoint{
		Version:            CheckpointVersion,
		SnapshotID:         snapshotID,
		BackupSpaceID:      backupSpaceID,
		MachineID:          machineID,
		MachineName:        machineName,
		HomeDir:            homeDir,
		DisplacedBackupDir: displacedBackupDir,
		Outcome:            OutcomeInProgress,
		UpdatedUnixMs:      now.UTC().UnixMilli(),
		Stages:             stages,
	}
}

// LoadCheckpoint loads a persisted Checkpoint from filePath, returning (nil, nil)
// when the file does not exist yet.
func LoadCheckpoint(filePath string) (*Checkpoint, error) {
	// Read the checkpoint bytes from disk, treating absence as a fresh restore.
	data, err := os.ReadFile(filePath)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.Wrapf(err, "read restore checkpoint %q", filePath)
	}

	// Unmarshal with fastjson without reflection.
	cp := &Checkpoint{}
	if err := cp.UnmarshalJSON(data); err != nil {
		return nil, errors.Wrapf(err, "parse restore checkpoint %q", filePath)
	}
	return cp, nil
}

// Save atomically persists c to filePath with strict 0600 file permissions.
func (c *Checkpoint) Save(filePath string, now time.Time) error {
	// Update timestamp and serialize deterministic JSON via fastjson.
	c.UpdatedUnixMs = now.UTC().UnixMilli()
	data, err := c.MarshalJSON()
	if err != nil {
		return errors.Wrap(err, "encode restore checkpoint")
	}
	data = append(data, '\n')

	// Write to a sibling temporary file, fsync, and atomically rename into place.
	dir := filepath.Dir(filePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return errors.Wrap(err, "create checkpoint parent directory")
	}
	f, err := os.CreateTemp(dir, ".spacewave-checkpoint-*")
	if err != nil {
		return errors.Wrap(err, "create temporary checkpoint file")
	}
	tmpPath := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return errors.Wrap(err, "write temporary checkpoint file")
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return errors.Wrap(err, "sync temporary checkpoint file")
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return errors.Wrap(err, "close temporary checkpoint file")
	}

	// Enforce strict 0600 permissions and atomically replace the durable checkpoint file.
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return errors.Wrap(err, "chmod temporary checkpoint file")
	}
	if err := os.Rename(tmpPath, filePath); err != nil {
		_ = os.Remove(tmpPath)
		return errors.Wrap(err, "commit checkpoint file")
	}
	return nil
}

// Stage returns the StageCheckpoint for id, initializing it when absent.
func (c *Checkpoint) Stage(id StageID) *StageCheckpoint {
	if c.Stages == nil {
		c.Stages = make(map[StageID]*StageCheckpoint, len(AllStages()))
	}
	st := c.Stages[id]
	if st == nil {
		st = &StageCheckpoint{Status: StageStatusPending}
		c.Stages[id] = st
	}
	return st
}

// IsStageDone reports whether id completed or was intentionally skipped.
func (c *Checkpoint) IsStageDone(id StageID) bool {
	st := c.Stage(id)
	return st.Status == StageStatusCompleted || st.Status == StageStatusSkipped
}

// IsItemCompleted reports whether itemKey is already recorded complete in id.
func (c *Checkpoint) IsItemCompleted(id StageID, itemKey string) bool {
	_, found := slices.BinarySearch(c.Stage(id).CompletedItems, itemKey)
	return found
}

// MarkItemCompleted records itemKey as complete in id without duplicates.
func (c *Checkpoint) MarkItemCompleted(id StageID, itemKey string) {
	st := c.Stage(id)
	if i, found := slices.BinarySearch(st.CompletedItems, itemKey); !found {
		st.CompletedItems = slices.Insert(st.CompletedItems, i, itemKey)
	}
}

// CompletedStages returns the ordered list of stages currently marked done.
func (c *Checkpoint) CompletedStages() []StageID {
	var done []StageID
	for _, id := range AllStages() {
		if c.IsStageDone(id) {
			done = append(done, id)
		}
	}
	return done
}

// MarshalJSON encodes c into JSON using fastjson with zero reflection.
func (c *Checkpoint) MarshalJSON() ([]byte, error) {
	// Populate the root JSON object with top-level checkpoint metadata.
	var arena fastjson.Arena
	root := arena.NewObject()
	root.Set("version", arena.NewNumberInt(cmp.Or(c.Version, CheckpointVersion)))
	root.Set("snapshot_id", arena.NewString(c.SnapshotID))
	root.Set("backup_space_id", arena.NewString(c.BackupSpaceID))
	root.Set("machine_id", arena.NewString(c.MachineID))
	root.Set("machine_name", arena.NewString(c.MachineName))

	// Populate target path, outcome, and update timestamp fields.
	root.Set("home_dir", arena.NewString(c.HomeDir))
	root.Set("displaced_backup_dir", arena.NewString(c.DisplacedBackupDir))
	root.Set("outcome", arena.NewString(string(c.Outcome)))
	root.Set("updated_unix_ms", arena.NewNumberString(strconv.FormatInt(c.UpdatedUnixMs, 10)))

	// Encode each of the 6 stages in deterministic order.
	stagesObj := arena.NewObject()
	for _, id := range AllStages() {
		st := c.Stage(id)
		stObj := arena.NewObject()
		stObj.Set("status", arena.NewString(string(st.Status)))
		stObj.Set("completed_items", stringSliceToJSON(&arena, st.CompletedItems))
		stObj.Set("warnings", stringSliceToJSON(&arena, st.Warnings))
		stObj.Set("waiting_spaces", waitingSpacesToJSON(&arena, st.WaitingSpaces))
		stObj.Set("displaced_files", displacedFilesToJSON(&arena, st.DisplacedFiles))
		stObj.Set("error", arena.NewString(st.Error))
		stagesObj.Set(string(id), stObj)
	}
	root.Set("stages", stagesObj)
	return root.MarshalTo(nil), nil
}

// UnmarshalJSON decodes JSON bytes into c using fastjson with zero reflection.
func (c *Checkpoint) UnmarshalJSON(data []byte) error {
	// Parse the root JSON object and verify its schema version.
	var p fastjson.Parser
	val, err := p.ParseBytes(data)
	if err != nil {
		return err
	}
	obj, err := val.Object()
	if err != nil {
		return err
	}
	version := val.GetInt("version")
	if version != CheckpointVersion {
		return errors.Errorf("unsupported restore checkpoint version %d", version)
	}

	// Read top-level checkpoint metadata fields.
	c.Version = version
	c.SnapshotID = string(val.GetStringBytes("snapshot_id"))
	c.BackupSpaceID = string(val.GetStringBytes("backup_space_id"))
	c.MachineID = string(val.GetStringBytes("machine_id"))
	c.MachineName = string(val.GetStringBytes("machine_name"))

	// Read target path, displaced backup directory, and outcome state.
	c.HomeDir = string(val.GetStringBytes("home_dir"))
	c.DisplacedBackupDir = string(val.GetStringBytes("displaced_backup_dir"))
	c.Outcome = Outcome(string(val.GetStringBytes("outcome")))
	c.UpdatedUnixMs = val.GetInt64("updated_unix_ms")
	c.Stages = make(map[StageID]*StageCheckpoint, len(AllStages()))

	// Read each persisted stage entry and ensure every canonical stage exists.
	if stagesVal := obj.Get("stages"); stagesVal != nil {
		for _, id := range AllStages() {
			stVal := stagesVal.Get(string(id))
			if stVal == nil {
				c.Stages[id] = &StageCheckpoint{Status: StageStatusPending}
				continue
			}
			c.Stages[id] = &StageCheckpoint{
				Status:         StageStatus(cmp.Or(string(stVal.GetStringBytes("status")), string(StageStatusPending))),
				CompletedItems: stringSliceFromJSON(stVal.GetArray("completed_items")),
				Warnings:       stringSliceFromJSON(stVal.GetArray("warnings")),
				WaitingSpaces:  waitingSpacesFromJSON(stVal.GetArray("waiting_spaces")),
				DisplacedFiles: displacedFilesFromJSON(stVal.GetArray("displaced_files")),
				Error:          string(stVal.GetStringBytes("error")),
			}
			slices.Sort(c.Stages[id].CompletedItems)
		}
	} else {
		for _, id := range AllStages() {
			c.Stages[id] = &StageCheckpoint{Status: StageStatusPending}
		}
	}
	if strings.TrimSpace(c.SnapshotID) == "" {
		return errors.New("checkpoint missing snapshot_id")
	}
	return nil
}

// stringSliceToJSON encodes a string slice into a fastjson array.
func stringSliceToJSON(arena *fastjson.Arena, items []string) *fastjson.Value {
	arr := arena.NewArray()
	for i, item := range items {
		arr.SetArrayItem(i, arena.NewString(item))
	}
	return arr
}

// stringSliceFromJSON decodes a fastjson array of strings.
func stringSliceFromJSON(vals []*fastjson.Value) []string {
	if len(vals) == 0 {
		return nil
	}
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		if sb, err := v.StringBytes(); err == nil {
			out = append(out, string(sb))
		}
	}
	return out
}

// waitingSpacesToJSON encodes waiting closed-Space entries into a fastjson array.
func waitingSpacesToJSON(arena *fastjson.Arena, items []WaitingSpaceFolder) *fastjson.Value {
	arr := arena.NewArray()
	for i, item := range items {
		o := arena.NewObject()
		o.Set("path", arena.NewString(item.Path))
		o.Set("space_id", arena.NewString(item.SpaceID))
		o.Set("object_key", arena.NewString(item.ObjectKey))
		o.Set("reason", arena.NewString(item.Reason))
		arr.SetArrayItem(i, o)
	}
	return arr
}

// waitingSpacesFromJSON decodes waiting closed-Space entries from a fastjson array.
func waitingSpacesFromJSON(vals []*fastjson.Value) []WaitingSpaceFolder {
	if len(vals) == 0 {
		return nil
	}
	out := make([]WaitingSpaceFolder, 0, len(vals))
	for _, v := range vals {
		out = append(out, WaitingSpaceFolder{
			Path:      string(v.GetStringBytes("path")),
			SpaceID:   string(v.GetStringBytes("space_id")),
			ObjectKey: string(v.GetStringBytes("object_key")),
			Reason:    string(v.GetStringBytes("reason")),
		})
	}
	return out
}

// displacedFilesToJSON encodes displaced dotfile backup records into a fastjson array.
func displacedFilesToJSON(arena *fastjson.Arena, items []DisplacedFile) *fastjson.Value {
	arr := arena.NewArray()
	for i, item := range items {
		o := arena.NewObject()
		o.Set("original_rel_path", arena.NewString(item.OriginalRelPath))
		o.Set("backup_path", arena.NewString(item.BackupPath))
		arr.SetArrayItem(i, o)
	}
	return arr
}

// displacedFilesFromJSON decodes displaced dotfile backup records from a fastjson array.
func displacedFilesFromJSON(vals []*fastjson.Value) []DisplacedFile {
	if len(vals) == 0 {
		return nil
	}
	out := make([]DisplacedFile, 0, len(vals))
	for _, v := range vals {
		out = append(out, DisplacedFile{
			OriginalRelPath: string(v.GetStringBytes("original_rel_path")),
			BackupPath:      string(v.GetStringBytes("backup_path")),
		})
	}
	return out
}
