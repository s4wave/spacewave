package s4wave_backup

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
)

// DefaultMachineProfileKey is the canonical World object key for a Space's
// MachineProfile.
const DefaultMachineProfileKey = "backup/machine-profile"

// NewMachineProfileBlock constructs an empty MachineProfile block.
func NewMachineProfileBlock() block.Block {
	return &MachineProfile{}
}

// Validate checks that the MachineProfile is well formed and does not
// override the unconditional exclusion on ~/.spacewave/ or on this machine's
// SPACEWAVE_STATE_PATH.
func (p *MachineProfile) Validate() error {
	return p.validate(forbiddenRelativePaths(p.GetHomeDir()))
}

// validate checks that the MachineProfile is well formed and keeps each of the
// home-relative forbidden paths excluded and locked.
func (p *MachineProfile) validate(forbiddenRel []string) error {
	// Require a non-nil profile with a machine identifier.
	if p == nil {
		return ErrProfileRequired
	}
	if strings.TrimSpace(p.GetMachineId()) == "" {
		return errors.New("machine profile machine_id is required")
	}

	// Validate each folder rule and guard against duplicate paths or
	// Spacewave state directory overrides.
	seen := make(map[string]struct{}, len(p.GetFolders()))
	for _, rule := range p.GetFolders() {
		if err := validateFolderRule(rule, seen, forbiddenRel); err != nil {
			return err
		}
	}
	return nil
}

// validateFolderRule checks one FolderRule entry for path hygiene, duplicate
// detection, Spacewave state exclusion, and CrossSpaceRef completeness.
func validateFolderRule(rule *FolderRule, seen map[string]struct{}, forbiddenRel []string) error {
	// Require a clean home-relative path that stays inside the home directory.
	if rule == nil {
		return errors.New("folder rule cannot be nil")
	}
	rawPath := rule.GetPath()
	clean := path.Clean(rawPath)
	if rawPath == "" || strings.HasPrefix(rawPath, "/") || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return errors.Errorf("invalid folder rule path %q", rawPath)
	}
	if _, dup := seen[clean]; dup {
		return errors.Errorf("duplicate folder rule path %q", clean)
	}
	seen[clean] = struct{}{}

	// Keep ~/.spacewave and SPACEWAVE_STATE_PATH unconditionally excluded and locked.
	for _, forb := range forbiddenRel {
		if clean == forb || strings.HasPrefix(clean, forb+"/") {
			if rule.GetDisposition() != FolderDisposition_FOLDER_DISPOSITION_EXCLUDE || !rule.GetLocked() {
				return ErrForbiddenFolderOverride
			}
		}
	}

	// Require a complete CrossSpaceRef on cross-Space delegations.
	if rule.GetDisposition() == FolderDisposition_FOLDER_DISPOSITION_CROSS_SPACE {
		ref := rule.GetCrossSpaceRef()
		if ref == nil || strings.TrimSpace(ref.GetSpaceId()) == "" || strings.TrimSpace(ref.GetObjectKey()) == "" {
			return errors.Errorf("cross-space rule %q requires space_id and object_key", clean)
		}
	}
	return nil
}

// CreateMachineProfile creates a new MachineProfile World object at key.
func CreateMachineProfile(ctx context.Context, ws world.WorldState, key string, profile *MachineProfile) error {
	// Validate the key and profile before writing to the World.
	if key == "" {
		return world.ErrEmptyObjectKey
	}
	if err := profile.Validate(); err != nil {
		return err
	}
	return createMachineProfile(ctx, ws, key, profile)
}

// createMachineProfile creates the MachineProfile World object of a validated
// profile.
func createMachineProfile(ctx context.Context, ws world.WorldState, key string, profile *MachineProfile) error {
	// Create the World object holding the MachineProfile root block.
	obj, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
		bcs.SetBlock(profile, true)
		return nil
	})
	world.ReleaseObjectState(obj)
	if err != nil {
		return errors.Wrapf(err, "create machine profile %q", key)
	}

	// Mark the object with the MachineProfile type ID.
	return world_types.SetObjectType(ctx, ws, key, MachineProfileTypeID)
}

// ReadMachineProfile reads the MachineProfile at key, or returns nil when
// the object does not exist.
func ReadMachineProfile(ctx context.Context, ws world.WorldState, key string) (*MachineProfile, error) {
	// Look up the object in the World.
	obj, found, err := ws.GetObject(ctx, key)
	if err != nil || !found {
		world.ReleaseObjectState(obj)
		return nil, err
	}
	defer world.ReleaseObjectState(obj)

	// Unmarshal the MachineProfile root block.
	var profile *MachineProfile
	_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		var unmarshalErr error
		profile, unmarshalErr = block.UnmarshalBlock[MachineProfile](ctx, bcs)
		return unmarshalErr
	})
	if err != nil {
		return nil, errors.Wrapf(err, "read machine profile %q", key)
	}
	if profile == nil {
		profile = &MachineProfile{}
	}
	return profile, nil
}

// WriteMachineProfile creates or updates the MachineProfile World object at key.
func WriteMachineProfile(ctx context.Context, ws world.WorldState, key string, profile *MachineProfile) error {
	// Validate the key and profile before mutating World state.
	if key == "" {
		return world.ErrEmptyObjectKey
	}
	if err := profile.Validate(); err != nil {
		return err
	}
	return writeMachineProfile(ctx, ws, key, profile)
}

// writeMachineProfile creates or updates the MachineProfile World object of a
// validated profile. It reads only its arguments, so it is safe in an operation.
func writeMachineProfile(ctx context.Context, ws world.WorldState, key string, profile *MachineProfile) error {
	// Create the object when it does not yet exist.
	obj, found, err := ws.GetObject(ctx, key)
	if err != nil || !found {
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		return createMachineProfile(ctx, ws, key, profile)
	}
	defer world.ReleaseObjectState(obj)

	// Replace the existing MachineProfile root block and ensure its type tag.
	_, _, err = world.AccessObjectState(ctx, obj, true, func(bcs *block.Cursor) error {
		bcs.SetBlock(profile, true)
		return nil
	})
	if err != nil {
		return errors.Wrapf(err, "write machine profile %q", key)
	}
	return world_types.SetObjectType(ctx, ws, key, MachineProfileTypeID)
}

// defaultForbiddenPaths returns the home-relative paths every MachineProfile
// keeps excluded and locked, whichever machine reads it.
func defaultForbiddenPaths() []string {
	return []string{".spacewave"}
}

// forbiddenRelativePaths returns clean slash-separated home-relative paths
// that MachineProfile must keep excluded and locked: ".spacewave" and, when
// SPACEWAVE_STATE_PATH lies inside homeDir, its raw and symlink-resolved
// relative forms.
func forbiddenRelativePaths(homeDir string) []string {
	// Always include the default .spacewave directory.
	roots := defaultForbiddenPaths()
	statePath := strings.TrimSpace(os.Getenv("SPACEWAVE_STATE_PATH"))
	if statePath == "" {
		return roots
	}

	// Resolve homeDir (falling back to os.UserHomeDir) and SPACEWAVE_STATE_PATH
	// in both raw and canonical forms to catch macOS symlinked roots.
	baseHome := strings.TrimSpace(homeDir)
	if baseHome == "" {
		if h, err := os.UserHomeDir(); err == nil {
			baseHome = h
		}
	}
	if baseHome == "" {
		return roots
	}
	homeForms := pathForms(baseHome)
	stateForms := pathForms(statePath)

	// Record every relative form of SPACEWAVE_STATE_PATH that lies inside homeDir.
	seen := map[string]struct{}{".spacewave": {}}
	for _, h := range homeForms {
		for _, s := range stateForms {
			rel, err := filepath.Rel(h, s)
			if err != nil {
				continue
			}
			clean := path.Clean(filepath.ToSlash(rel))
			if clean == "." || clean == ".." || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "../") {
				continue
			}
			if _, ok := seen[clean]; ok {
				continue
			}
			seen[clean] = struct{}{}
			roots = append(roots, clean)
		}
	}
	return roots
}

// pathForms returns cleaned absolute and symlink-resolved forms of p.
func pathForms(p string) []string {
	// Normalize p to an absolute path when possible.
	clean := filepath.Clean(p)
	if abs, err := filepath.Abs(clean); err == nil {
		clean = filepath.Clean(abs)
	}
	out := []string{clean}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		resolvedClean := filepath.Clean(resolved)
		if resolvedClean != clean {
			out = append(out, resolvedClean)
		}
	}
	return out
}
