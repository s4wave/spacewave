package unixfs_git

import (
	"bytes"
	"crypto"

	"github.com/go-git/go-git/v6/config"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/format/index"
	"github.com/go-git/go-git/v6/plumbing/hash"
	"github.com/pkg/errors"
)

const (
	// DotGitConfigSection is the config section that marks a projected .git
	// directory as belonging to a Spacewave worktree.
	DotGitConfigSection = "spacewave"
	// DotGitConfigWorktreeKey is the option in DotGitConfigSection that holds
	// the object key of the worktree.
	DotGitConfigWorktreeKey = "worktree"
)

// DotGitWorktree holds the .git files of one checked-out worktree. A .git
// projection combines it with the shared repository, so Git sees a regular
// checkout. It is immutable.
type DotGitWorktree struct {
	// objectKey identifies the worktree.
	objectKey string
	// head is the HEAD of the worktree, or nil to use the repository HEAD.
	head *plumbing.Reference
	// index is the encoded index file.
	index []byte
}

// NewDotGitWorktree renders the .git files of the worktree objectKey.
//
// head is a symbolic reference for a branch, which may be unborn, or a hash
// reference when detached. Nil uses the repository HEAD. Nil idx is an empty
// index.
func NewDotGitWorktree(objectKey string, head *plumbing.Reference, idx *index.Index) (*DotGitWorktree, error) {
	content, err := encodeDotGitIndex(idx)
	if err != nil {
		return nil, errors.Wrap(err, "encode index")
	}
	return &DotGitWorktree{objectKey: objectKey, head: head, index: content}, nil
}

// encodeDotGitIndex renders idx as an index file with its SHA-1 trailer. A nil
// idx renders an empty index.
//
// The file omits the stat data of each entry. Stored stat data describes the
// host file an entry was staged from, not the file mounted next to the
// projection, so Git must not use it to conclude that a file is unchanged.
// Without it Git compares the content.
func encodeDotGitIndex(idx *index.Index) ([]byte, error) {
	// Choose the oldest version that can carry the entry flags, whatever
	// version was stored. Git reads both.
	out := &index.Index{Version: 2}
	if idx != nil {
		out.Entries = make([]*index.Entry, len(idx.Entries))
		for i, ent := range idx.Entries {
			if ent.IntentToAdd || ent.SkipWorktree {
				out.Version = 3
			}
			out.Entries[i] = &index.Entry{
				Name:         ent.Name,
				Hash:         ent.Hash,
				Mode:         ent.Mode,
				Stage:        ent.Stage,
				SkipWorktree: ent.SkipWorktree,
				IntentToAdd:  ent.IntentToAdd,
			}
		}
	}

	// Encode the entries and the checksum trailer.
	var buf bytes.Buffer
	if err := index.NewEncoder(&buf, hash.New(crypto.SHA1)).Encode(out); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// applyConfig turns a repository config into that of a regular checkout.
func (w *DotGitWorktree) applyConfig(cfg *config.Config) {
	// Describe a checkout with its files next to the .git directory.
	cfg.Core.IsBare = false
	cfg.Core.Worktree = ""

	// Name the worktree so that tools can find it from its checkout.
	cfg.Raw.Section(DotGitConfigSection).SetOption(DotGitConfigWorktreeKey, w.objectKey)
}
