package core_tagdetector

import (
	"context"

	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_tagdetector "github.com/s4wave/spacewave/sdk/scene/tagdetector"
	"github.com/sirupsen/logrus"
)

// layout is what the detector measures against and what it moves, read from
// the World at one seqno. Tag IDs are tag36h11 numbers.
type layout struct {
	// anchors are the still tags by ID: tags placed in frames that no pose
	// track moves.
	anchors map[int]anchor
	// cameras are the frames that follow the camera.
	cameras []follower
	// tags are the tags the node moves, by ID.
	tags map[int]movingTag
}

// anchor is a still tag, at a known place in its tree.
type anchor struct {
	// root is the key of the tree's root frame.
	root string
	// toRoot maps the tag's frame into the root.
	toRoot *s4wave_scene.Transform
	// size is the tag's black square edge.
	size float64
}

// follower is a frame the node's pose track moves.
type follower struct {
	// frameKey is the frame's key.
	frameKey string
	// root is the key of the tree's root frame.
	root string
	// fromRoot maps the root into the frame's parent.
	fromRoot *s4wave_scene.Transform
}

// movingTag is a tag in a frame the node moves.
type movingTag struct {
	follower
	// size is the tag's black square edge.
	size float64
}

// readLayout reads the layout through ws. A frame or a tag the detector
// cannot place, such as a live frame under another moving frame or a tag
// number printed twice, is logged and left out, since a wrong pose is worse
// than none. Only a World failure returns an error.
func readLayout(ctx context.Context, le *logrus.Entry, ws world.WorldState, flowgraphKey, nodeID string) (*layout, error) {
	// Collect the frames whose LivePose names this node's poses port.
	l := &layout{anchors: make(map[int]anchor), tags: make(map[int]movingTag)}
	frames, err := s4wave_scene.LiveFrames(ctx, ws, flowgraphKey)
	if err != nil {
		return nil, err
	}
	for _, key := range frames {
		f, tag, ok, err := readFollower(ctx, le, ws, key, nodeID)
		if err != nil {
			return nil, err
		}
		switch {
		case !ok:
		case tag == nil:
			l.cameras = append(l.cameras, f)
		default:
			l.tags[int(tag.GetTagId())] = movingTag{follower: f, size: tag.GetSize()}
		}
	}

	// Collect the still tags, counting each placed number once per print.
	prints := make(map[int]int)
	err = world_types.IterateObjectsWithType(ctx, ws, s4wave_scene.SpatialTagTypeID, func(tagKey string) (bool, error) {
		// Read the placed tag36h11 tags.
		tag, err := s4wave_scene.ReadSpatialTag(ctx, ws, tagKey)
		if err != nil || tag.GetFamily() != s4wave_scene.SpatialTagFamily_SPATIAL_TAG_FAMILY_TAG36H11 {
			return err == nil, err
		}
		frameKey, placed, err := s4wave_scene.PlacedFrame(ctx, ws, tagKey)
		if err != nil || !placed {
			return err == nil, err
		}

		// Anchor the tags whose frames stay still.
		at, err := s4wave_scene.ResolveFrame(ctx, ws, frameKey)
		if err != nil {
			return false, err
		}
		id := int(tag.GetTagId())
		prints[id]++
		if !at.Live {
			l.anchors[id] = anchor{root: at.Root, toRoot: at.ToRoot, size: tag.GetSize()}
		}
		return true, nil
	})
	if err != nil {
		return nil, err
	}

	// Drop a number placed twice: its detection matches either print.
	for id, n := range prints {
		if n > 1 {
			le.WithField("tag-id", id).Warn("tag number is placed more than once, ignoring it")
			delete(l.anchors, id)
			delete(l.tags, id)
		}
	}
	return l, nil
}

// readFollower reads the live frame at key, and the tag36h11 tag placed in
// it if any. It reports false for a frame another node or port moves, or one
// the detector cannot place.
func readFollower(ctx context.Context, le *logrus.Entry, ws world.WorldState, key, nodeID string) (follower, *s4wave_scene.SpatialTag, bool, error) {
	// Select the frames this node's poses port moves.
	frame, err := s4wave_scene.ReadSpatialFrame(ctx, ws, key)
	if err != nil {
		return follower{}, nil, false, err
	}
	matched := false
	for _, live := range frame.AllLivePoses() {
		if live.GetNodeId() == nodeID && live.GetPort() == s4wave_tagdetector.PosesPort {
			matched = true
			break
		}
	}
	if !matched {
		return follower{}, nil, false, nil
	}

	// Place the frame's parent, which must stay still.
	fle := le.WithField("frame", key)
	parent, found, err := world.LookupGraphObjectKey(ctx, ws, key, s4wave_scene.PredSpatialParent.String())
	if err != nil {
		return follower{}, nil, false, err
	}
	if !found {
		fle.Warn("live frame has no parent, ignoring it")
		return follower{}, nil, false, nil
	}
	at, err := s4wave_scene.ResolveFrame(ctx, ws, parent)
	if err != nil {
		return follower{}, nil, false, err
	}
	if at.Live {
		fle.Warn("live frame is under another moving frame, ignoring it")
		return follower{}, nil, false, nil
	}
	f := follower{frameKey: key, root: at.Root, fromRoot: at.ToRoot.Inverse()}

	// Read the tag placed in the frame, if the frame holds one.
	obj, holds, err := s4wave_scene.FrameObject(ctx, ws, key)
	if err != nil || !holds {
		return f, nil, err == nil, err
	}
	typeID, err := world_types.GetObjectType(ctx, ws, obj)
	if err != nil || typeID != s4wave_scene.SpatialTagTypeID {
		return f, nil, err == nil, err
	}
	tag, err := s4wave_scene.ReadSpatialTag(ctx, ws, obj)
	if err != nil {
		return follower{}, nil, false, err
	}
	if tag.GetFamily() != s4wave_scene.SpatialTagFamily_SPATIAL_TAG_FAMILY_TAG36H11 {
		fle.Warn("live frame holds a tag the detector does not find, ignoring it")
		return follower{}, nil, false, nil
	}
	return f, tag, true, nil
}
