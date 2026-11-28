package s4wave_scene_capture

import (
	"context"
	"strings"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// Splat is one Make a splat action: it turns a video file in a UnixFS object,
// such as a Drive, into a splat object through a capture Flowgraph run.
type Splat struct {
	// Capture is the capture Flowgraph. Its VideoKey is the video object the
	// action creates.
	Capture Capture
	// DriveKey is the UnixFS object holding the video file.
	DriveKey string
	// Path is the video file's path in DriveKey.
	Path string
	// FlowgraphKey is the capture Flowgraph the action creates.
	FlowgraphKey string
	// RunKey is the run the action starts.
	RunKey string
	// ClusterKey is the Cluster that receives the run's Jobs.
	ClusterKey string
	// Placement optionally places the run's Jobs on one Worker.
	Placement *forge_worker.Placement
}

// Start creates the video object, the capture Flowgraph and its run, in ws,
// as one change when ws is one transaction. None of the keys may exist.
func (s *Splat) Start(ctx context.Context, ws world.WorldState, sender peer.ID) error {
	// Store the video, then the Flowgraph that reads it.
	if err := StoreVideo(ctx, ws, s.Capture.VideoKey, s.DriveKey, s.Path); err != nil {
		return err
	}
	update, err := s.Capture.Graph()
	if err != nil {
		return err
	}
	op := &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: s.FlowgraphKey, Name: "Make a splat"}
	if _, err := op.ApplyWorldOp(ctx, nil, ws, sender); err != nil {
		return err
	}
	if _, err := s4wave_flowgraph.UpdateFlowgraph(ctx, ws, s.FlowgraphKey, update); err != nil {
		return err
	}

	// Start the run, which decodes the video first.
	return flowgraph_run.StartRun(ctx, ws, sender, s.RunKey, s.FlowgraphKey, s.ClusterKey, s.Placement)
}

// StoreVideo creates videoKey as the frames Step's video input: a UnixFS
// directory whose one entry, VideoFile, is the file at path in the UnixFS
// object driveKey. The entry refers to the file's own node, so no video bytes
// are copied, and later changes to the Drive leave the video as it was.
func StoreVideo(ctx context.Context, ws world.WorldState, videoKey, driveKey, path string) error {
	// Find the file's node in the Drive.
	ref, err := lookupFileRef(ctx, ws, driveKey, path)
	if err != nil {
		return err
	}

	// Write the directory that names the node VideoFile.
	var root *block.BlockRef
	err = ws.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Write the directory node as a new root block.
		btx, bcs := cs.BuildTransactionAtRef(nil, nil)
		bcs.SetBlock(&unixfs_block.FSNode{
			NodeType:    unixfs_block.NodeType_NodeType_DIRECTORY,
			ModTime:     timestamppb.Now(),
			Permissions: 0o755,
			DirectoryEntry: []*unixfs_block.Dirent{{
				Name: VideoFile, NodeRef: ref, NodeType: unixfs_block.NodeType_NodeType_FILE,
			}},
		}, true)
		var err error
		root, _, err = btx.Write(ctx, true)
		return err
	})
	if err != nil {
		return err
	}

	// Root the video object at the directory.
	obj, err := ws.CreateObject(ctx, videoKey, &bucket.ObjectRef{RootRef: root})
	world.ReleaseObjectState(obj)
	if err != nil {
		return err
	}
	return world_types.SetObjectType(ctx, ws, videoKey, unixfs_world.FSNodeTypeID)
}

// lookupFileRef returns the node of the regular file at the slash-separated
// path in the UnixFS object key.
func lookupFileRef(ctx context.Context, ws world.WorldState, key, path string) (*block.BlockRef, error) {
	// Open the object as an FSNode tree.
	fsType, _, err := unixfs_world.LookupFsType(ctx, ws, key)
	if err != nil {
		return nil, err
	}
	obj, err := world.MustGetObject(ctx, ws, key)
	if err != nil {
		return nil, err
	}
	defer world.ReleaseObjectState(obj)

	// Walk the path to the file's entry.
	var ref *block.BlockRef
	_, _, err = unixfs_world.AccessUnixfsObject(ctx, obj, false, fsType, func(tree *unixfs_block.FSTree) error {
		names := strings.Split(strings.Trim(path, "/"), "/")
		for i, name := range names {
			next, dirent, err := tree.LookupFollowDirent(name)
			if err != nil {
				return errors.Wrap(err, path)
			}
			if dirent == nil {
				return errors.Errorf("%s: no such file in %s", path, key)
			}
			if i == len(names)-1 {
				if dirent.GetNodeType() != unixfs_block.NodeType_NodeType_FILE {
					return errors.Errorf("%s: not a regular file", path)
				}
				ref = dirent.GetNodeRef().Clone()
				return nil
			}
			tree = next
		}
		return nil
	}, nil)
	return ref, err
}
