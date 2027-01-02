package space_backup_restore

import (
	"errors"
	"testing"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/storage/memory"
)

type errHeadStorer struct {
	*memory.Storage
	headErr error
}

func (s *errHeadStorer) Reference(name plumbing.ReferenceName) (*plumbing.Reference, error) {
	if name == plumbing.HEAD && s.headErr != nil {
		return nil, s.headErr
	}
	return s.Storage.Reference(name)
}

func TestExtractGitRepoPropagatesHeadReadError(t *testing.T) {
	st := &errHeadStorer{
		Storage: memory.NewStorage(),
		headErr: errors.New("corrupt HEAD reference"),
	}
	repo := &git.Repository{Storer: st}
	err := extractGitRepoToDisk(repo, t.TempDir(), true)
	if err == nil {
		t.Fatal("extractGitRepoToDisk silently ignored non-ErrReferenceNotFound HEAD error")
	}
}
