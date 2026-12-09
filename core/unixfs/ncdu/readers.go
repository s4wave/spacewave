package ncdu

import (
	"context"
	"io"
	"time"

	"github.com/pkg/errors"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_rpc "github.com/s4wave/spacewave/db/unixfs/rpc"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	s4wave_unixfs "github.com/s4wave/spacewave/sdk/unixfs"
	"github.com/sirupsen/logrus"
)

// RPCReader implements DirReader over a Spacewave daemon FSHandleResourceService.
type RPCReader struct {
	rootSvc   s4wave_unixfs.SRPCFSHandleResourceServiceClient
	resClient *resource_client.Client
}

// NewRPCReader wraps a mounted root UnixFS handle service as a DirReader.
func NewRPCReader(
	rootSvc s4wave_unixfs.SRPCFSHandleResourceServiceClient,
	resClient *resource_client.Client,
) *RPCReader {
	// Return a reader bound to the root UnixFS handle and resource client.
	return &RPCReader{
		rootSvc:   rootSvc,
		resClient: resClient,
	}
}

// ReadDir lists immediate children of relPath over FSHandleResourceService.
func (r *RPCReader) ReadDir(ctx context.Context, relPath string) ([]DirEntry, error) {
	// Open the directory handle for relPath (or reuse root when empty).
	svc, release, err := r.lookup(ctx, relPath)
	if err != nil {
		return nil, err
	}
	defer release()

	// Stream directory entries until the done sentinel or EOF.
	strm, err := svc.Readdir(ctx, &s4wave_unixfs.HandleReaddirRequest{})
	if err != nil {
		return nil, err
	}
	defer strm.Close()

	// Collect each streamed directory entry into a slice.
	var out []DirEntry
	for {
		resp, err := strm.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if resp.GetDone() {
			break
		}
		ent := resp.GetEntry()
		if ent == nil {
			continue
		}
		var modTime time.Time
		if mt := ent.GetModTime(); mt != 0 {
			modTime = time.Unix(mt, 0)
		}
		out = append(out, DirEntry{
			Name:      ent.GetName(),
			IsDir:     ent.GetIsDir(),
			IsSymlink: ent.GetIsSymlink(),
			Size:      ent.GetSize(),
			ModTime:   modTime,
			Mode:      ent.GetMode(),
		})
	}
	return out, nil
}

// Remove deletes name from parentPath over FSHandleResourceService.
func (r *RPCReader) Remove(ctx context.Context, parentPath, name string) error {
	// Resolve the parent directory and invoke Remove.
	svc, release, err := r.lookup(ctx, parentPath)
	if err != nil {
		return err
	}
	defer release()
	_, err = svc.Remove(ctx, &s4wave_unixfs.HandleRemoveRequest{
		Names: []string{name},
	})
	return err
}

func (r *RPCReader) lookup(
	ctx context.Context,
	relPath string,
) (s4wave_unixfs.SRPCFSHandleResourceServiceClient, func(), error) {
	// Return the root service directly when relPath is empty.
	if relPath == "" {
		return r.rootSvc, func() {}, nil
	}

	// Look up the child directory and wrap its resource reference.
	resp, err := r.rootSvc.LookupPath(ctx, &s4wave_unixfs.HandleLookupPathRequest{Path: relPath})
	if err != nil {
		return nil, nil, err
	}
	ref := r.resClient.CreateResourceReference(resp.GetResourceId())
	client, err := ref.GetClient()
	if err != nil {
		ref.Release()
		return nil, nil, err
	}
	return s4wave_unixfs.NewSRPCFSHandleResourceServiceClient(client), ref.Release, nil
}

// WorldReader implements DirReader directly over an in-process world.Engine
// UnixFS object, suitable for embedded TUI ObjectViewers such as GLaDOS.
type WorldReader struct {
	handle *unixfs.FSHandle
	cursor *unixfs_world.FSCursor
}

// NewWorldReader opens objKey on engine as a live UnixFS DirReader.
// Call Close when finished to release the underlying World cursor and handle.
func NewWorldReader(
	ctx context.Context,
	engine world.Engine,
	objKey string,
) (*WorldReader, error) {
	// Require a mounted World engine and non-empty object key.
	if engine == nil {
		return nil, errors.New("mounted World engine required")
	}
	if objKey == "" {
		return nil, errors.New("UnixFS object key required")
	}

	// Follow the UnixFS object in the World with a silent logger.
	log := logrus.New()
	log.SetOutput(io.Discard)
	le := logrus.NewEntry(log)
	ws := world.NewEngineWorldState(engine, true)
	cursor, err := unixfs_world.FollowUnixfsRef(
		ctx,
		le,
		ws,
		&unixfs_world.UnixfsRef{ObjectKey: objKey},
		"",
		true,
	)
	if err != nil {
		return nil, errors.Wrap(err, "follow UnixFS object "+objKey)
	}

	// Wrap the live UnixFS cursor in a filesystem handle.
	handle, err := unixfs.NewFSHandle(cursor)
	if err != nil {
		cursor.Release()
		return nil, errors.Wrap(err, "open UnixFS handle "+objKey)
	}
	return &WorldReader{
		handle: handle,
		cursor: cursor,
	}, nil
}

// Close releases the underlying UnixFS handle and World cursor.
func (w *WorldReader) Close() {
	// Release the handle before the backing cursor.
	if w == nil {
		return
	}
	if w.handle != nil {
		w.handle.Release()
		w.handle = nil
	}
	if w.cursor != nil {
		w.cursor.Release()
		w.cursor = nil
	}
}

// ReadDir lists immediate children of relPath directly from the World handle.
func (w *WorldReader) ReadDir(ctx context.Context, relPath string) ([]DirEntry, error) {
	// Navigate to relPath from the root handle when non-empty.
	dir := w.handle
	if relPath != "" {
		child, _, err := w.handle.LookupPath(ctx, relPath)
		if err != nil {
			if child != nil {
				child.Release()
			}
			return nil, err
		}
		defer child.Release()
		dir = child
	}

	// Enumerate children and populate metadata from each child node.
	var out []DirEntry
	err := dir.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		item := DirEntry{
			Name:      ent.GetName(),
			IsDir:     ent.GetIsDirectory(),
			IsSymlink: ent.GetIsSymlink(),
		}
		if remote, ok := ent.(*unixfs_rpc.FSCursorDirent); ok && remote.GetInfo().SizeVT() != 0 {
			info := remote.GetInfo()
			item.Size = info.GetSize()
			item.Mode = info.GetMode()
			if mt := info.GetModTime(); mt != nil {
				item.ModTime = mt.AsTime()
			}
		} else if child, lookupErr := dir.Lookup(ctx, ent.GetName()); lookupErr == nil {
			if info, infoErr := child.GetFileInfo(ctx); infoErr == nil {
				if info.Size() >= 0 {
					item.Size = uint64(info.Size()) //nolint:gosec // non-negative file size.
				}
				item.ModTime = info.ModTime()
				item.Mode = uint32(info.Mode())
			}
			child.Release()
		}
		out = append(out, item)
		return nil
	})
	return out, err
}

// Remove deletes name from parentPath on the backing World UnixFS handle.
func (w *WorldReader) Remove(ctx context.Context, parentPath, name string) error {
	// Navigate to the parent directory and remove the named child.
	dir := w.handle
	if parentPath != "" {
		child, _, err := w.handle.LookupPath(ctx, parentPath)
		if err != nil {
			if child != nil {
				child.Release()
			}
			return err
		}
		defer child.Release()
		dir = child
	}
	return dir.Remove(ctx, []string{name}, time.Now())
}
