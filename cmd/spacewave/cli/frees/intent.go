package cli_frees

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aperturerobotics/fastjson"
	"github.com/pkg/errors"
)

// FileName is the intent file's name in the state root.
const FileName = "collector-frees.json"

// FilePath returns the intent file under stateRoot.
func FilePath(stateRoot string) string {
	return filepath.Join(stateRoot, FileName)
}

// ReadFile reads the intent under stateRoot. A missing file is the empty
// intent, so a host that never named a Volume keeps frees off everywhere. A
// file that does not parse or validate is an error, never the empty intent,
// since reading it as empty would turn frees off on a Volume the operator
// named, and the next switch-on would recount the whole Volume.
func ReadFile(stateRoot string) (*Intent, error) {
	// Read the file, taking a missing one as the empty intent.
	data, err := os.ReadFile(FilePath(stateRoot))
	if os.IsNotExist(err) {
		return &Intent{}, nil
	}
	if err != nil {
		return nil, errors.Wrap(err, "read collector frees intent")
	}

	// Parse and validate it. The generated reader stops at the object's
	// closing brace, so a file holding anything after it, such as the tail of
	// a longer intent overwritten in place, is refused here.
	if err := fastjson.ValidateBytes(data); err != nil {
		return nil, errors.Wrapf(err, "parse collector frees intent %s", FilePath(stateRoot))
	}
	intent := &Intent{}
	if err := intent.UnmarshalJSON(data); err != nil {
		return nil, errors.Wrapf(err, "parse collector frees intent %s", FilePath(stateRoot))
	}
	if err := Validate(intent); err != nil {
		return nil, errors.Wrapf(err, "collector frees intent %s", FilePath(stateRoot))
	}
	return intent, nil
}

// WriteFile replaces the intent under stateRoot. It writes a temporary file
// beside it, syncs it and renames it over the old one, so a crash leaves
// either the old intent or the new one, never a torn file that refuses the
// next start.
func WriteFile(stateRoot string, intent *Intent) error {
	// Validate and marshal the intent with a trailing newline.
	if err := Validate(intent); err != nil {
		return err
	}
	data, err := intent.MarshalJSON()
	if err != nil {
		return errors.Wrap(err, "marshal collector frees intent")
	}
	data = append(data, '\n')

	// Write and sync a temporary file beside the intent.
	tmp, err := os.CreateTemp(stateRoot, FileName+".*")
	if err != nil {
		return errors.Wrap(err, "create collector frees intent")
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return errors.Wrap(err, "write collector frees intent")
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return errors.Wrap(err, "sync collector frees intent")
	}
	if err := tmp.Close(); err != nil {
		return errors.Wrap(err, "close collector frees intent")
	}

	// Rename it over the intent and sync the directory entry.
	if err := os.Rename(tmpPath, FilePath(stateRoot)); err != nil {
		return errors.Wrap(err, "replace collector frees intent")
	}
	dir, err := os.Open(stateRoot)
	if err != nil {
		return errors.Wrap(err, "open state root")
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return errors.Wrap(err, "sync state root")
	}
	return nil
}

// Validate checks that every entry names a Volume, as a bare file name, and
// that the entries are sorted by name with no name repeated.
func Validate(intent *Intent) error {
	var prev string
	for i, vol := range intent.GetVolume() {
		name := vol.GetName()
		if err := ValidateName(name); err != nil {
			return err
		}
		if i != 0 && name <= prev {
			return errors.Errorf("collector frees volume %q is repeated or out of order", name)
		}
		prev = name
	}
	return nil
}

// ValidateName checks that name is a bare Volume file name without its
// extension.
func ValidateName(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("collector frees volume name is empty")
	}
	if name != filepath.Base(name) || name == "." || name == ".." {
		return errors.Errorf("collector frees volume name %q is not a bare file name", name)
	}
	return nil
}

// Find returns the entry for the Volume name, or nil when the intent keeps
// its frees off.
func (x *Intent) Find(name string) *Volume {
	vols := x.GetVolume()
	i, ok := slices.BinarySearchFunc(vols, name, compareName)
	if !ok {
		return nil
	}
	return vols[i]
}

// Put adds vol, replacing any entry with its name, and keeps the order.
func (x *Intent) Put(vol *Volume) {
	i, ok := slices.BinarySearchFunc(x.Volume, vol.GetName(), compareName)
	if ok {
		x.Volume[i] = vol
		return
	}
	x.Volume = slices.Insert(x.Volume, i, vol)
}

// Remove drops the entry for the Volume name, turning its frees off.
func (x *Intent) Remove(name string) {
	i, ok := slices.BinarySearchFunc(x.Volume, name, compareName)
	if ok {
		x.Volume = slices.Delete(x.Volume, i, i+1)
	}
}

// compareName orders an entry against a Volume name.
func compareName(vol *Volume, name string) int {
	return strings.Compare(vol.GetName(), name)
}
