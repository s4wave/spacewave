//go:build !js && !tinygo

package space_exec

import (
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"

	"github.com/aperturerobotics/controllerbus/controller"
	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	controller_exec "github.com/aperturerobotics/controllerbus/controller/exec"
	"github.com/aperturerobotics/starpc/rpcstream"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/csync"
	"github.com/aperturerobotics/util/filter"
	"github.com/aperturerobotics/util/pipesock"
	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-billy/v6/memfs"
	"github.com/pkg/errors"
	spacewave "github.com/s4wave/spacewave"
	"github.com/s4wave/spacewave/bldr"
	bldr_sandbox "github.com/s4wave/spacewave/bldr/sandbox"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	app_web "github.com/s4wave/spacewave/web"
)

// CarriedSDKSources returns the embedded TypeScript SDK and vendored
// dependency source closure carried inside the Spacewave binary.
func CarriedSDKSources() map[string]fs.FS {
	const vendorRoot = "vendor/github.com/aperturerobotics/"
	return map[string]fs.FS{
		".":    spacewave.DistSources,
		"bldr": bldr.DistSources,
		"web":  app_web.DistSources,

		// The SDK imports these dependency sources by their vendored paths.
		vendorRoot + "controllerbus/controller":                 controller.DistSources,
		vendorRoot + "controllerbus/controller/configset/proto": configset_proto.DistSources,
		vendorRoot + "controllerbus/controller/exec":            controller_exec.DistSources,
		vendorRoot + "starpc/rpcstream":                         rpcstream.DistSources,
		vendorRoot + "starpc/srpc":                              srpc.DistSources,
		vendorRoot + "util/backoff":                             backoff.DistSources,
		vendorRoot + "util/csync":                               csync.DistSources,
		vendorRoot + "util/filter":                              filter.DistSources,
		vendorRoot + "util/pipesock":                            pipesock.DistSources,
	}
}

// NewCarriedSDKCursor builds an in-memory UnixFS cursor containing the carried
// TypeScript SDK source closure and its /sdk module symlink without writing
// anything to host disk. The caller owns and must release the returned cursor.
func NewCarriedSDKCursor() (unixfs.FSCursor, error) {
	// Populate a fresh in-memory filesystem in deterministic sorted path order.
	mem := memfs.New()
	sources := CarriedSDKSources()
	for _, target := range slices.Sorted(maps.Keys(sources)) {
		if !fs.ValidPath(target) {
			return nil, errors.Errorf("invalid carried sdk target path %q", target)
		}
		if err := copyEmbeddedToBilly(mem, target, sources[target]); err != nil {
			return nil, errors.Wrapf(err, "materialize carried sdk %s in memory", target)
		}
	}

	// Wire vendor/github.com/s4wave/spacewave to /sdk so module imports resolve
	// cleanly when mounted at /sdk inside the sandbox.
	const moduleParent = "vendor/github.com/s4wave"
	if err := mem.MkdirAll(moduleParent, 0o755); err != nil {
		return nil, errors.Wrap(err, "create carried sdk module parent")
	}
	if err := mem.Symlink(bldr_sandbox.DefaultSDKDir, path.Join(moduleParent, "spacewave")); err != nil {
		return nil, errors.Wrap(err, "link carried sdk module path")
	}
	return unixfs_billy.NewBillyFSCursor(mem, ""), nil
}

// copyEmbeddedToBilly copies every regular file in src under prefix in dst.
func copyEmbeddedToBilly(dst billy.Filesystem, prefix string, src fs.FS) error {
	return fs.WalkDir(src, ".", func(rel string, entry fs.DirEntry, walkErr error) error {
		// Propagate walk errors and create directories as needed.
		if walkErr != nil {
			return walkErr
		}
		destPath := rel
		if prefix != "." {
			if rel == "." {
				destPath = prefix
			} else {
				destPath = path.Join(prefix, rel)
			}
		}
		if entry.IsDir() {
			if destPath == "." {
				return nil
			}
			return dst.MkdirAll(destPath, 0o755)
		}

		// Open the embedded source file and destination in-memory file.
		if err := dst.MkdirAll(path.Dir(destPath), 0o755); err != nil {
			return err
		}
		in, err := src.Open(rel)
		if err != nil {
			return err
		}
		out, err := dst.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			_ = in.Close()
			return err
		}

		// Stream file contents into memory and report the first I/O error.
		_, copyErr := io.Copy(out, in)
		closeOutErr := out.Close()
		closeInErr := in.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeOutErr != nil {
			return closeOutErr
		}
		return closeInErr
	})
}
