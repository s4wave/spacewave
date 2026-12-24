package os_space

import (
	"context"
	"encoding/hex"
	"strings"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	git_world "github.com/s4wave/spacewave/db/git/world"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// IsUnixFSType reports whether objType names a content-addressed Space World
// UnixFS tree type. A live FSHostVolume has no immutable root and is rejected.
func IsUnixFSType(objType string) bool {
	return objType == unixfs_world.FSNodeTypeID || objType == unixfs_world.FSObjectTypeID
}

// IsCommitSHA reports whether s is a 40-character lowercase hex Git commit SHA.
func IsCommitSHA(s string) bool {
	return os_workspace.IsLowerHex(s, 40)
}

// IsCleanPin reports whether s is a non-empty pin token free of whitespace,
// control characters, path separators, and ref delimiters.
func IsCleanPin(s string) bool {
	// Accept printable ASCII only, excluding the characters a key or path uses.
	for i := range len(s) {
		b := s[i]
		if b <= 0x20 || b >= 0x7f || b == '/' || b == '\\' || b == '@' {
			return false
		}
	}
	return s != ""
}

// ValidateBlockRefPin trims raw and returns it when it is a syntactically valid
// UnixFS BlockRef or hex digest pin. It reads no storage.
func ValidateBlockRefPin(raw string) (string, error) {
	// Reject empty pins, whitespace, control characters, and path/ref delimiters.
	pin := strings.TrimSpace(raw)
	if pin == "" {
		return "", errors.Wrap(ErrUnpinnedSource, "immutable UnixFS pin is required")
	}
	if !IsCleanPin(pin) {
		return "", errors.Wrapf(ErrSourcePinMismatch, "malformed UnixFS pin %q", raw)
	}

	// Accept either a valid non-empty base58 BlockRef or a hex hash digest.
	if ref, err := block.UnmarshalBlockRefB58(pin); err == nil && ref != nil && ref.Validate(false) == nil {
		return pin, nil
	}
	if isHexDigest(pin) {
		return pin, nil
	}
	return "", errors.Wrapf(ErrSourcePinMismatch, "malformed UnixFS pin %q", raw)
}

// MatchBlockRefPin compares pin with ref's canonical string and hex hash digest,
// and returns the canonical string when either matches.
func MatchBlockRefPin(pin string, ref *block.BlockRef) (string, bool) {
	// An empty pin or ref matches nothing.
	trimmed := strings.TrimSpace(pin)
	if trimmed == "" || ref == nil || ref.GetEmpty() {
		return "", false
	}

	// Match the canonical BlockRef string first, then the hex digest in either case.
	canonical := ref.MarshalString()
	if trimmed == canonical {
		return canonical, true
	}
	if digest := hex.EncodeToString(ref.GetHash().MarshalDigest()); digest != "" && strings.EqualFold(trimmed, digest) {
		return canonical, true
	}
	return "", false
}

// VerifyCommitPin confirms that pin is a full commit SHA stored in the Space
// World Git Repo at key, and returns it in lowercase.
func VerifyCommitPin(ctx context.Context, ws world.WorldState, key, pin string) (string, error) {
	// Require a full commit SHA so a mutable branch name is refused before opening the repo.
	sha := strings.ToLower(strings.TrimSpace(pin))
	if !IsCommitSHA(sha) {
		return "", errors.Wrapf(ErrSourcePinMismatch, "git repo %q pin %q must be a 40-char commit SHA", key, pin)
	}

	// Look the commit up in this Space's repo object.
	_, _, err := git_world.AccessWorldObjectRepo(ctx, ws, key, false, nil, nil, nil, func(repo *git.Repository) error {
		commit, err := repo.CommitObject(plumbing.NewHash(sha))
		if err != nil {
			return errors.Wrapf(ErrSourcePinMismatch, "commit %s not found in repo %q: %v", sha, key, err)
		}
		if commit.Hash.String() != sha {
			return errors.Wrapf(ErrSourcePinMismatch, "commit hash %s != %s", commit.Hash.String(), sha)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return sha, nil
}

// isHexDigest reports whether s is an even-length hexadecimal hash digest of at
// least 128 bits, in either case.
func isHexDigest(s string) bool {
	return len(s) >= 32 && len(s)%2 == 0 && os_workspace.IsLowerHex(strings.ToLower(s), len(s))
}
