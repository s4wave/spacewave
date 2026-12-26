package device_reclaim

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
)

const (
	// EnvHoldPath overrides the default per-user host reclaim hold file path.
	EnvHoldPath = "SPACEWAVE_HOST_RECLAIM_PATH"
	// holdFileName is the file name stored under the user's Spacewave config dir.
	holdFileName = "host-reclaim.json"
)

// ErrHoldChanged is returned when Release specifies an expected hold ID that no
// longer matches the persisted hold.
var ErrHoldChanged = errors.New("host reclaim hold changed before release")

// HoldState is the persisted per-user host reclaim hold state.
type HoldState struct {
	// Held reports whether the computer is currently held by its owner.
	Held bool
	// HoldID uniquely identifies one reclaim action so stale releases or stale
	// confirmations from an earlier hold cannot satisfy a newer hold.
	HoldID string
	// Reason is the optional operator-provided reclaim reason.
	Reason string
	// UpdatedAt is the RFC3339Nano UTC timestamp of the last state transition.
	UpdatedAt string
	// Damaged reports that the hold file existed but could not be read or parsed;
	// damaged files always fail closed with Held=true.
	Damaged bool
	// DamageError explains why the hold file was treated as damaged.
	DamageError string
}

// DefaultHoldPath returns the per-user host reclaim hold file path.
func DefaultHoldPath() string {
	if override := strings.TrimSpace(os.Getenv(EnvHoldPath)); override != "" {
		return filepath.Clean(override)
	}
	cfgDir, err := os.UserConfigDir()
	if err != nil || strings.TrimSpace(cfgDir) == "" {
		home, homeErr := os.UserHomeDir()
		if homeErr != nil || strings.TrimSpace(home) == "" {
			return filepath.Join(os.TempDir(), "spacewave", holdFileName)
		}
		cfgDir = filepath.Join(home, ".config")
	}
	return filepath.Join(cfgDir, "spacewave", holdFileName)
}

// ReadHold reads the persisted hold file at path. A missing file means the
// computer is available (Held=false). Any unreadable, empty, or malformed file
// fails closed to Held=true with Damaged=true.
func ReadHold(path string) HoldState {
	// Treat a missing hold file as available, and any other read error as held.
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return HoldState{Held: false}
		}
		return HoldState{Held: true, Damaged: true, DamageError: err.Error()}
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return HoldState{Held: true, Damaged: true, DamageError: "hold file is empty"}
	}

	// Parse the JSON object strictly; any malformed document fails closed.
	var p fastjson.Parser
	val, err := p.ParseBytes(data)
	if err != nil {
		return HoldState{Held: true, Damaged: true, DamageError: "parse hold file: " + err.Error()}
	}
	obj, err := val.Object()
	if err != nil {
		return HoldState{Held: true, Damaged: true, DamageError: "hold file root must be a JSON object"}
	}

	// Extract the required boolean held flag and metadata fields.
	heldVal := obj.Get("held")
	if heldVal == nil || (heldVal.Type() != fastjson.TypeTrue && heldVal.Type() != fastjson.TypeFalse) {
		return HoldState{Held: true, Damaged: true, DamageError: "hold file missing boolean held field"}
	}
	state := HoldState{
		Held:      heldVal.GetBool(),
		HoldID:    strings.TrimSpace(string(val.GetStringBytes("hold_id"))),
		Reason:    strings.TrimSpace(string(val.GetStringBytes("reason"))),
		UpdatedAt: strings.TrimSpace(string(val.GetStringBytes("updated_at"))),
	}
	if state.Held && state.HoldID == "" {
		return HoldState{Held: true, Damaged: true, DamageError: "held state is missing hold_id"}
	}
	return state
}

// WriteHold atomically writes state to path using temp-file + fsync + rename +
// parent-dir sync so a crash at any point leaves either the old or new hold.
func WriteHold(path string, state HoldState) error {
	// Ensure the parent directory exists with owner-only permissions.
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return errors.Wrap(err, "create host reclaim directory")
	}

	// Encode the hold JSON deterministically without reflection.
	var a fastjson.Arena
	obj := a.NewObject()
	if state.Held {
		obj.Set("held", a.NewTrue())
	} else {
		obj.Set("held", a.NewFalse())
	}
	if state.HoldID != "" {
		obj.Set("hold_id", a.NewString(state.HoldID))
	}
	if state.Reason != "" {
		obj.Set("reason", a.NewString(state.Reason))
	}
	if state.UpdatedAt != "" {
		obj.Set("updated_at", a.NewString(state.UpdatedAt))
	}
	encoded := append(obj.MarshalTo(nil), '\n')

	// Create a sibling temporary file with owner-only permissions.
	tmp, err := os.CreateTemp(dir, ".host-reclaim-*.tmp")
	if err != nil {
		return errors.Wrap(err, "create temporary hold file")
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return errors.Wrap(err, "chmod temporary hold file")
	}

	// Flush, close, and atomically rename the temporary hold file into place.
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		return errors.Wrap(err, "write temporary hold file")
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return errors.Wrap(err, "sync temporary hold file")
	}
	if err := tmp.Close(); err != nil {
		return errors.Wrap(err, "close temporary hold file")
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return errors.Wrap(err, "rename hold file into place")
	}
	cleanup = false

	// Sync the parent directory so the rename survives power loss.
	if df, err := os.Open(dir); err == nil {
		_ = df.Sync()
		_ = df.Close()
	}
	return nil
}

// Reclaim persists a new hold with a fresh unique HoldID so every reclaim
// action has its own identity across rapid reclaim/release/reclaim cycles.
func Reclaim(path, reason string) (HoldState, error) {
	// Mint a fresh HoldID and write the new hold atomically.
	id, err := newHoldID()
	if err != nil {
		return HoldState{}, err
	}
	state := HoldState{
		Held:      true,
		HoldID:    id,
		Reason:    strings.TrimSpace(reason),
		UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
	if err := WriteHold(path, state); err != nil {
		return HoldState{}, err
	}
	return state, nil
}

// Release clears the persisted hold at path. When expectedHoldID is non-empty,
// Release refuses with ErrHoldChanged if the current hold carries a different
// HoldID so a stale request cannot undo a newer reclaim.
func Release(path, expectedHoldID string) (HoldState, error) {
	// Fence against a newer reclaim when the caller named the hold it saw.
	current := ReadHold(path)
	expected := strings.TrimSpace(expectedHoldID)
	if expected != "" && current.HoldID != expected {
		return HoldState{}, errors.Wrapf(ErrHoldChanged, "expected %q, found %q", expected, current.HoldID)
	}
	state := HoldState{
		Held:      false,
		HoldID:    current.HoldID,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
	if err := WriteHold(path, state); err != nil {
		return HoldState{}, err
	}
	return state, nil
}

// newHoldID returns a 128-bit random hex identifier for one hold.
func newHoldID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", errors.Wrap(err, "generate host reclaim hold ID")
	}
	return hex.EncodeToString(raw[:]), nil
}
