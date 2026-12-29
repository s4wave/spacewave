//go:build !js

package devtool

import (
	"context"
	"io/fs"
	"os"
	"path"
	"strings"
	"sync"

	"github.com/pkg/errors"
	bldr_project_controller "github.com/s4wave/spacewave/bldr/project/controller"
	bldr_sandbox "github.com/s4wave/spacewave/bldr/sandbox"
	vite "github.com/s4wave/spacewave/bldr/web/bundler/vite"
)

// frontendChangeNotifier delivers accepted workspace edits to the live
// frontend compiler.
type frontendChangeNotifier interface {
	// Change reports applied file creates, writes, and deletes to Vite.
	Change(ctx context.Context, changes []*vite.DevelopmentChange) error
}

// frontendWorkspaceSync applies validated Space source edits pushed over the
// per-build Unix socket into the sandbox ephemeral copy-on-write /workspace
// using os.Root confinement, then notifies the live FrontendService.
type frontendWorkspaceSync struct {
	// workspaceDir is the canonical absolute path of the sandbox /workspace tree.
	workspaceDir string
	// service receives file change notifications after edits land in /workspace.
	service frontendChangeNotifier
	// mtx serializes workspace mutations and compiler change notifications.
	mtx sync.Mutex
}

// newFrontendWorkspaceSync constructs a confined workspace sync server for
// workspaceDir and service.
func newFrontendWorkspaceSync(workspaceDir string, service frontendChangeNotifier) *frontendWorkspaceSync {
	return &frontendWorkspaceSync{
		workspaceDir: workspaceDir,
		service:      service,
	}
}

// ApplySourceChanges validates every requested change, applies regular-file
// creates, writes, and deletes strictly inside workspaceDir without following
// symlinks, and forwards the resulting change list to Vite.
func (s *frontendWorkspaceSync) ApplySourceChanges(
	ctx context.Context,
	req *bldr_sandbox.ApplySourceChangesRequest,
) (*bldr_sandbox.ApplySourceChangesResponse, error) {
	// Validate all requested paths and change kinds before touching /workspace.
	rawChanges := req.GetChanges()
	if len(rawChanges) == 0 {
		return &bldr_sandbox.ApplySourceChangesResponse{}, nil
	}
	normPaths := make([]string, len(rawChanges))
	for i, ch := range rawChanges {
		normPath, err := bldr_sandbox.ValidateSourceChange(ch)
		if err != nil {
			return nil, err
		}
		normPaths[i] = normPath
	}

	// Apply the validated edits strictly within an os.Root handle over workspaceDir.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	root, err := os.OpenRoot(s.workspaceDir)
	if err != nil {
		return nil, errors.Wrap(err, "open sandbox workspace root")
	}
	viteChanges := make([]*vite.DevelopmentChange, 0, len(rawChanges))
	for i, ch := range rawChanges {
		normPath := normPaths[i]
		switch ch.GetKind() {
		case bldr_sandbox.SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_UNLINK:
			if err := root.Remove(normPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
				_ = root.Close()
				return nil, errors.Wrapf(err, "remove workspace file %q", normPath)
			}
			viteChanges = append(viteChanges, &vite.DevelopmentChange{
				Path: normPath,
				Kind: vite.DevelopmentChangeKind_DevelopmentChangeKind_UNLINK,
			})
		case bldr_sandbox.SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_ADD,
			bldr_sandbox.SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_CHANGE:
			if err := writeWorkspaceFile(root, normPath, ch.GetContent(), ch.GetMode()); err != nil {
				_ = root.Close()
				return nil, err
			}
			kind := vite.DevelopmentChangeKind_DevelopmentChangeKind_CHANGE
			if ch.GetKind() == bldr_sandbox.SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_ADD {
				kind = vite.DevelopmentChangeKind_DevelopmentChangeKind_ADD
			}
			viteChanges = append(viteChanges, &vite.DevelopmentChange{
				Path: normPath,
				Kind: kind,
			})
		}
	}
	if err := root.Close(); err != nil {
		return nil, errors.Wrap(err, "close sandbox workspace root")
	}

	// Notify the live frontend compiler so Vite emits HMR updates.
	if s.service != nil && len(viteChanges) > 0 {
		if err := s.service.Change(ctx, viteChanges); err != nil {
			return nil, errors.Wrap(err, "notify frontend compiler of workspace edits")
		}
	}
	return &bldr_sandbox.ApplySourceChangesResponse{}, nil
}

// writeWorkspaceFile writes content into normPath inside root, creating missing
// parent directories and replacing any existing symlink without following it.
func writeWorkspaceFile(root *os.Root, normPath string, content []byte, rawMode uint32) error {
	// Create parent directories component by component inside the confined root.
	dir := path.Dir(normPath)
	if dir != "." {
		cur := ""
		for seg := range strings.SplitSeq(dir, "/") {
			if cur == "" {
				cur = seg
			} else {
				cur = cur + "/" + seg
			}
			if err := root.Mkdir(cur, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
				return errors.Wrapf(err, "create workspace directory %q", cur)
			}
		}
	}

	// Remove any existing symlink at the target so untrusted code cannot redirect writes.
	if info, err := root.Lstat(normPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			if rmErr := root.Remove(normPath); rmErr != nil {
				return errors.Wrapf(rmErr, "remove symlink at %q", normPath)
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return errors.Wrapf(err, "lstat workspace file %q", normPath)
	}

	// Write the full regular-file contents with normalized permission bits.
	mode := fs.FileMode(rawMode & 0o777)
	if mode == 0 {
		mode = 0o644
	}
	f, err := root.OpenFile(normPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return errors.Wrapf(err, "open workspace file %q", normPath)
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		return errors.Wrapf(err, "write workspace file %q", normPath)
	}
	if err := f.Close(); err != nil {
		return errors.Wrapf(err, "close workspace file %q", normPath)
	}
	return nil
}

// _ is a type assertion
var (
	_ bldr_sandbox.SRPCSandboxFrontendSyncServer = (*frontendWorkspaceSync)(nil)
	_ frontendChangeNotifier                     = (*bldr_project_controller.FrontendService)(nil)
)
