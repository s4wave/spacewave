package backup_restore

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/pkg/errors"
	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
)

// ExecGitCloner clones standalone Git checkouts using a CommandRunner.
type ExecGitCloner struct {
	// runner executes git subprocesses.
	runner backup_macos.CommandRunner
}

// NewExecGitCloner constructs an ExecGitCloner backed by runner (defaulting to
// ExecCommandRunner when runner is nil).
func NewExecGitCloner(runner backup_macos.CommandRunner) *ExecGitCloner {
	if runner == nil {
		runner = backup_macos.NewExecCommandRunner()
	}
	return &ExecGitCloner{runner: runner}
}

// CloneCheckout clones rec into destDir and checks out the recorded pushed
// commit (or branch when no pushed commit is recorded).
func (c *ExecGitCloner) CloneCheckout(ctx context.Context, rec *s4wave_backup.GitCheckoutRecord, destDir string) error {
	// Validate the Git checkout metadata and guard against flag injection.
	if rec == nil {
		return errors.New("backup/restore: git checkout record is required")
	}
	remoteURL := strings.TrimSpace(rec.GetRemoteUrl())
	if remoteURL == "" || strings.HasPrefix(remoteURL, "-") {
		return errors.Errorf("backup/restore: invalid git remote URL %q for %q", remoteURL, rec.GetPath())
	}
	targetRef := strings.TrimSpace(rec.GetPushedCommit())
	if targetRef == "" {
		targetRef = strings.TrimSpace(rec.GetBranch())
	}
	if strings.HasPrefix(targetRef, "-") {
		return errors.Errorf("backup/restore: invalid git checkout ref %q for %q", targetRef, rec.GetPath())
	}

	// Stage the clone into a sibling temporary directory so failures leave no debris.
	parent := filepath.Dir(destDir)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return errors.Wrapf(err, "create parent directory for git checkout %q", rec.GetPath())
	}
	stageParent, err := os.MkdirTemp(parent, ".spacewave-git-*")
	if err != nil {
		return errors.Wrapf(err, "create staging directory for git checkout %q", rec.GetPath())
	}
	defer func() { _ = os.RemoveAll(stageParent) }()
	stageDir := filepath.Join(stageParent, "repo")
	res, err := c.runner.Run(ctx, backup_macos.CommandRequest{
		Name: "git",
		Args: []string{"clone", "--", remoteURL, stageDir},
	})
	if err != nil {
		return errors.Wrapf(err, "git clone %q: %s", remoteURL, strings.TrimSpace(string(res.Stderr)))
	}

	// Check out the recorded pushed commit or branch inside the staged clone.
	if targetRef != "" {
		coRes, err := c.runner.Run(ctx, backup_macos.CommandRequest{
			Name: "git",
			Args: []string{"-C", stageDir, "checkout", targetRef},
		})
		if err != nil {
			return errors.Wrapf(err, "git checkout %q in %q: %s", targetRef, rec.GetPath(), strings.TrimSpace(string(coRes.Stderr)))
		}
	}

	// Atomically move the finished repository into destDir.
	if err := os.Rename(stageDir, destDir); err != nil {
		return errors.Wrapf(err, "install git checkout %q", rec.GetPath())
	}
	return nil
}

// _ is a type assertion
var _ GitCloner = ((*ExecGitCloner)(nil))
