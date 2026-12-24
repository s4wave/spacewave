package resource_git

import (
	"bytes"
	"context"
	"encoding/binary"
	"slices"
	"strings"
	"time"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/format/index"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/go-git/go-git/v6/utils/merkletrie"
	merkletrie_index "github.com/go-git/go-git/v6/utils/merkletrie/index"
	"github.com/go-git/go-git/v6/utils/merkletrie/noder"
	"github.com/pkg/errors"
	s4wave_git "github.com/s4wave/spacewave/sdk/git"
)

// maxListBytes bounds the approximate size of one page of a list response,
// well below the largest message the RPC transport accepts.
const maxListBytes = 4 << 20

// listEntryBytes is the approximate encoded size of a list entry without its
// path: two hashes, two modes and the field headers.
const listEntryBytes = 100

// diffTrees returns the files that differ between two trees, sorted by path. It
// reads only the subtrees whose hashes differ.
func diffTrees(ctx context.Context, from, to noder.Noder) ([]*s4wave_git.FileChange, error) {
	// Compare the trees.
	changes, err := merkletrie.DiffTreeContext(ctx, from, to, equalNodes)
	if err != nil {
		return nil, err
	}

	// Convert each changed file.
	out := make([]*s4wave_git.FileChange, 0, len(changes))
	for _, change := range changes {
		fc := &s4wave_git.FileChange{}
		if change.From != nil {
			fc.Path = change.From.String()
			fc.OldHash, fc.OldMode = splitNodeHash(change.From.Hash())
		}
		if change.To != nil {
			fc.Path = change.To.String()
			fc.NewHash, fc.NewMode = splitNodeHash(change.To.Hash())
		}
		out = append(out, fc)
	}
	slices.SortFunc(out, func(a, b *s4wave_git.FileChange) int {
		return strings.Compare(a.GetPath(), b.GetPath())
	})
	return out, nil
}

// equalNodes compares two nodes. An index directory has no hash, which it
// reports as zeros, so it never equals another node and is descended into.
func equalNodes(a, b noder.Hasher) bool {
	hashA, hashB := a.Hash(), b.Hash()
	return bytes.Equal(hashA, hashB) && slices.ContainsFunc(hashA, func(b byte) bool { return b != 0 })
}

// splitNodeHash splits a node hash into the object hash and the file mode that
// follows it.
func splitNodeHash(nodeHash []byte) (string, uint32) {
	split := len(nodeHash) - 4
	hash, _ := plumbing.FromBytes(nodeHash[:split])
	return hash.String(), binary.LittleEndian.Uint32(nodeHash[split:])
}

// treeNode returns the root node of the tree of a commit, or of the empty tree
// for the zero hash.
func treeNode(repo *git.Repository, commitHash plumbing.Hash) (noder.Noder, error) {
	// Use the empty tree when there is no commit.
	if commitHash == plumbing.ZeroHash {
		return object.NewTreeRootNode(&object.Tree{}), nil
	}

	// Load the root tree of the commit.
	commit, err := repo.CommitObject(commitHash)
	if err != nil {
		return nil, errors.Wrap(err, "commit object")
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, errors.Wrap(err, "commit tree")
	}
	return object.NewTreeRootNode(tree), nil
}

// diffCommits returns the files that differ between two commits. The zero hash
// is the empty tree.
func diffCommits(ctx context.Context, repo *git.Repository, from, to plumbing.Hash) ([]*s4wave_git.FileChange, error) {
	// Open the root trees.
	fromNode, err := treeNode(repo, from)
	if err != nil {
		return nil, err
	}
	toNode, err := treeNode(repo, to)
	if err != nil {
		return nil, err
	}

	// Compare them.
	return diffTrees(ctx, fromNode, toNode)
}

// diffCommitWithIndex returns the files that differ between a commit and an
// index. The zero hash is the empty tree.
func diffCommitWithIndex(ctx context.Context, repo *git.Repository, commit plumbing.Hash, idx *index.Index) ([]*s4wave_git.FileChange, error) {
	// Leave out the entries that only announce a file to be added later.
	fromNode, err := treeNode(repo, commit)
	if err != nil {
		return nil, err
	}
	staged := &index.Index{Entries: slices.DeleteFunc(slices.Clone(idx.Entries), func(ent *index.Entry) bool {
		return ent.IntentToAdd
	})}
	return diffTrees(ctx, fromNode, merkletrie_index.NewRootNode(staged))
}

// pageChanges returns the first changes after the path startAfter that fit in
// one response, and whether more follow.
func pageChanges(changes []*s4wave_git.FileChange, startAfter string) ([]*s4wave_git.FileChange, bool) {
	// Skip the previous pages.
	if startAfter != "" {
		next := slices.IndexFunc(changes, func(fc *s4wave_git.FileChange) bool { return fc.GetPath() > startAfter })
		if next < 0 {
			return nil, false
		}
		changes = changes[next:]
	}

	// Take changes until the page is full.
	var size int
	for i, fc := range changes {
		size += len(fc.GetPath()) + listEntryBytes
		if size > maxListBytes && i > 0 {
			return changes[:i], true
		}
	}
	return changes, false
}

// headCommit returns the commit HEAD is at, or the zero hash without commits.
func headCommit(repo *git.Repository) (plumbing.Hash, error) {
	// Report a branch without commits as the zero hash.
	head, err := repo.Head()
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return plumbing.ZeroHash, nil
	}
	if err != nil {
		return plumbing.ZeroHash, errors.Wrap(err, "head")
	}
	return head.Hash(), nil
}

// checkExpectedHead rejects a change prepared against another HEAD. An empty
// expected hash is a HEAD without commits.
func checkExpectedHead(head plumbing.Hash, expected string) error {
	// Compare the hashes, with an empty one for no commits.
	actual := ""
	if head != plumbing.ZeroHash {
		actual = head.String()
	}
	if actual != expected {
		return errors.Errorf("HEAD moved: it is at %q, expected %q", actual, expected)
	}
	return nil
}

// checkFilePath rejects a path that cannot name a file of a worktree.
func checkFilePath(name string) error {
	for part := range strings.SplitSeq(name, "/") {
		switch {
		case part == "" || part == "." || part == ".." || strings.ContainsRune(part, 0):
			return errors.Errorf("invalid path: %q", name)
		case strings.EqualFold(part, ".git") || strings.EqualFold(part, "git~1"):
			return errors.Errorf("path is inside a .git directory: %q", name)
		}
	}
	return nil
}

// parentDirs yields the parent directories of a slash-separated path, from the
// closest to the outermost.
func parentDirs(name string) func(yield func(string) bool) {
	return func(yield func(string) bool) {
		for i := strings.LastIndexByte(name, '/'); i > 0; i = strings.LastIndexByte(name[:i], '/') {
			if !yield(name[:i]) {
				return
			}
		}
	}
}

// nameUse is what an index update does with a name.
type nameUse int

const (
	// nameKept is a name the update does not mention.
	nameKept nameUse = iota
	// nameRemoved is a file to remove.
	nameRemoved
	// nameDir is a parent directory of a file to set.
	nameDir
	// nameFile is a file to set.
	nameFile
)

// updateIndex replaces the entries named by set and removes those named by
// remove. An entry also replaces the entries beneath its path and any at one of
// its parent directories, because a name is either a file or a directory.
func updateIndex(idx *index.Index, set []*index.Entry, remove []string) error {
	// Classify the names. A file to set wins over a removal of that name.
	uses := make(map[string]nameUse, len(set)+len(remove))
	for _, name := range remove {
		uses[name] = nameRemoved
	}
	for _, ent := range set {
		if uses[ent.Name] == nameFile {
			return errors.Errorf("duplicate path: %q", ent.Name)
		}
		uses[ent.Name] = nameFile
	}
	for _, ent := range set {
		for dir := range parentDirs(ent.Name) {
			if uses[dir] == nameFile {
				return errors.Errorf("path is both a file and a directory: %q", dir)
			}
			uses[dir] = nameDir
		}
	}

	// Drop every entry that a new one replaces, and those whose parent
	// directory becomes a file.
	idx.Entries = slices.DeleteFunc(idx.Entries, func(ent *index.Entry) bool {
		if uses[ent.Name] != nameKept {
			return true
		}
		for dir := range parentDirs(ent.Name) {
			if uses[dir] == nameFile {
				return true
			}
		}
		return false
	})

	// Add the new entries in index order. The cached trees no longer match.
	idx.Entries = append(idx.Entries, set...)
	slices.SortFunc(idx.Entries, func(a, b *index.Entry) int {
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return int(a.Stage) - int(b.Stage)
	})
	idx.Cache = nil
	return nil
}

// applyChanges moves the index entries of the changed files to their new
// version.
func applyChanges(idx *index.Index, changes []*s4wave_git.FileChange) error {
	// Split the changes into files to set and files to remove.
	now := time.Now()
	var set []*index.Entry
	var remove []string
	for _, fc := range changes {
		if fc.GetNewHash() == "" {
			remove = append(remove, fc.GetPath())
			continue
		}
		set = append(set, &index.Entry{
			Name:       fc.GetPath(),
			Hash:       plumbing.NewHash(fc.GetNewHash()),
			Mode:       filemode.FileMode(fc.GetNewMode()),
			CreatedAt:  now,
			ModifiedAt: now,
		})
	}
	return updateIndex(idx, set, remove)
}

// isUnmerged reports whether an entry is one side of an unresolved conflict.
// Git stores zero for a merged entry, unlike the constant index.Merged.
func isUnmerged(ent *index.Entry) bool {
	return ent.Stage != 0
}

// checkFileMode returns the Git mode of a file whose content a caller supplies.
func checkFileMode(mode uint32) (filemode.FileMode, error) {
	switch fm := filemode.FileMode(mode); fm {
	case filemode.Regular, filemode.Executable, filemode.Symlink:
		return fm, nil
	default:
		return 0, errors.Errorf("unsupported file mode: %o", mode)
	}
}
