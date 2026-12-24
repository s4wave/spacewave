package forge_lib_git_clone

import (
	"net/url"
	"os"
	"path/filepath"

	"github.com/go-git/go-billy/v6/osfs"
	"github.com/go-git/go-git/v6/plumbing/transport"
	"github.com/go-git/go-git/v6/storage"
	"github.com/pkg/errors"
	forge_hostaccess "github.com/s4wave/spacewave/forge/hostaccess"
)

// gitDirLoader opens the Git directory at exactly the path it is given. The Git
// client's default loader would also try the path with .git appended, which
// names a sibling that the operator did not list.
var gitDirLoader = transport.NewFilesystemLoader(osfs.New(""), true)

// hostLoader opens only the host repositories that the Worker's operator lets
// jobs read. The Git client asks it for every file URL and local path that a
// clone or a stored remote names.
type hostLoader struct {
	// host is the host access the Worker grants, or nil for none.
	host *forge_hostaccess.Policy
}

// Load opens the repository at the path of u once the operator grants it. The
// repository is the .git directory in that path, or else the path itself.
func (l *hostLoader) Load(u *url.URL) (storage.Storer, error) {
	// The operator lists paths on this host, so refuse a URL that names one.
	if u.Host != "" {
		return nil, errors.Wrapf(forge_hostaccess.ErrDenied, "read repository on host %q (a file URL must not name a host)", u.Host)
	}
	if err := l.host.CheckReadRepository(u.Path); err != nil {
		return nil, err
	}

	// Choose the Git directory. A .git file or link leads to a directory that
	// the operator did not list and that a job may be able to write.
	gitDir := filepath.Join(u.Path, ".git")
	info, err := os.Lstat(gitDir) //nolint:gosec // CheckReadRepository matched the path against the operator's list.
	switch {
	case errors.Is(err, os.ErrNotExist):
		gitDir = u.Path
	case err != nil:
		return nil, err
	case !info.IsDir():
		return nil, errors.Wrapf(forge_hostaccess.ErrDenied, "host repository %q keeps its Git directory elsewhere (list and clone that directory)", u.Path)
	}
	return gitDirLoader.Load(&url.URL{Scheme: "file", Path: gitDir})
}

// _ is a type assertion
var _ transport.Loader = (*hostLoader)(nil)
