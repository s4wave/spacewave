//go:build !js && !wasip1

package volume_s4db

import "os"

// VolumeIdentity identifies one local s4db Volume file by canonical path and
// OS filesystem identity so readers reject symlink or remote-host mismatches.
type VolumeIdentity struct {
	// VolumeID is the logical Volume identifier derived from the filename.
	VolumeID string
	// Path is the canonical filesystem path to the .s4wave file.
	Path string
	// Dev is the POSIX device identifier (zero on platforms without one).
	Dev uint64
	// Ino is the POSIX inode identifier (zero on platforms without one).
	Ino uint64
}

// StatVolumeIdentity reads path's filesystem identity for same-machine verification.
func StatVolumeIdentity(volumeID, path string) (VolumeIdentity, error) {
	info, err := os.Stat(path)
	if err != nil {
		return VolumeIdentity{}, err
	}
	dev, ino := fileDevIno(info)
	return VolumeIdentity{
		VolumeID: volumeID,
		Path:     path,
		Dev:      dev,
		Ino:      ino,
	}, nil
}

// MatchesIdentity reports whether current agrees with expected on device and inode.
// When neither side carries POSIX (dev, ino), canonical path or os.SameFile must match.
func (id VolumeIdentity) MatchesIdentity(other VolumeIdentity) bool {
	// Compare POSIX device and inode numbers whenever either side provides them.
	if id.Dev != 0 || other.Dev != 0 {
		if id.Dev != other.Dev {
			return false
		}
	}
	if id.Ino != 0 || other.Ino != 0 {
		if id.Ino != other.Ino {
			return false
		}
	}
	if id.Path == "" || other.Path == "" {
		return false
	}

	// Fall back to path / os.SameFile equality when POSIX identifiers are absent.
	if id.Dev == 0 && other.Dev == 0 && id.Ino == 0 && other.Ino == 0 {
		if id.Path == other.Path {
			return true
		}
		infoA, errA := os.Stat(id.Path)
		infoB, errB := os.Stat(other.Path)
		return errA == nil && errB == nil && os.SameFile(infoA, infoB)
	}
	return true
}
