package s4wave_prom

import (
	"context"
	"regexp"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_kvtx "github.com/s4wave/spacewave/db/kvtx/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// DashboardKeyPrefix prefixes the World object key of every Dashboard.
const DashboardKeyPrefix = DashboardTypeID + "/"

// TargetKeyPrefix prefixes the World object key of every Scrape target.
const TargetKeyPrefix = TargetTypeID + "/"

// labelNamePattern matches a Prometheus label name.
var labelNamePattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// Validate requires a well-formed World object key. The app's create menu
// names a Dashboard with a flat key such as metrics-1 and the CLI with
// prom/dashboard/<id>; both are accepted, as other create ops accept them.
func (o *CreateDashboardOp) Validate() error {
	return validateObjectKey(o.GetObjectKey())
}

// validateObjectKey rejects an empty key, a NUL byte, a leading or trailing
// slash, and an empty, "." or ".." path segment.
func validateObjectKey(key string) error {
	// Require a non-empty key without NUL bytes.
	if key == "" {
		return world.ErrEmptyObjectKey
	}
	if strings.ContainsRune(key, 0) {
		return errors.Errorf("object key %q contains a NUL byte", key)
	}

	// Require every slash-separated segment to name something.
	for seg := range strings.SplitSeq(key, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return errors.Errorf("object key %q has an empty, \".\" or \"..\" segment", key)
		}
	}
	return nil
}

// ApplyWorldOp creates the Dashboard with the starter panels of the jobs the
// World's targets carry. The panel ids follow their positions, so a replica
// replaying the op stores the same Dashboard.
func (o *CreateDashboardOp) ApplyWorldOp(ctx context.Context, _ *logrus.Entry, ws world.WorldState, _ peer.ID) (bool, error) {
	// Require a valid key before reading the World.
	if err := o.Validate(); err != nil {
		return false, err
	}

	// Choose the starter panels from the targets' jobs.
	jobs, err := TargetJobs(ctx, ws)
	if err != nil {
		return false, err
	}
	dash := starterDashboard(jobs, func(i int) string { return "starter-" + strconv.Itoa(i+1) })

	// Create the Dashboard object and its type edge.
	return false, CreateDashboard(ctx, ws, o.GetObjectKey(), dash)
}

// Validate requires a target key and a meta whose scrape config and labels
// a scrape process accepts.
func (o *SetTargetMetaOp) Validate() error {
	// Require a target key of the form prom/target/<id>.
	id, found := strings.CutPrefix(o.GetObjectKey(), TargetKeyPrefix)
	if !found || id == "" || strings.ContainsAny(id, "/\x00") {
		return errors.New("target object key must have the form prom/target/<id>")
	}

	// Require a meta, so the op never clears a target's configuration.
	meta := o.GetMeta()
	if meta == nil {
		return errors.New("target meta is empty")
	}

	// Check the scrape config the process reads. A target without a URL
	// stores only the samples written to it.
	if meta.GetScrape().GetUrl() != "" {
		if err := meta.GetScrape().Validate(); err != nil {
			return err
		}
	}

	// Require valid label names in ascending order without repeats.
	prev := ""
	for i, l := range meta.GetLabels().GetLabels() {
		if !labelNamePattern.MatchString(l.GetName()) {
			return errors.Errorf("invalid label name %q", l.GetName())
		}
		if i > 0 && l.GetName() <= prev {
			return errors.Errorf("labels must be sorted by name without repeats, at %q", l.GetName())
		}
		prev = l.GetName()
	}
	return nil
}

// ApplyWorldOp replaces the meta of the existing target, leaving its status
// and samples in place.
func (o *SetTargetMetaOp) ApplyWorldOp(ctx context.Context, _ *logrus.Entry, ws world.WorldState, _ peer.ID) (bool, error) {
	// Require a valid op before reading the World.
	if err := o.Validate(); err != nil {
		return false, err
	}

	// Require an existing Scrape target at the key.
	typeID, err := world_types.GetObjectType(ctx, ws, o.GetObjectKey())
	if err != nil {
		return false, err
	}
	if typeID != TargetTypeID {
		return false, errors.Errorf("%q is not a Scrape target", o.GetObjectKey())
	}

	// Store the new meta in the target's tree.
	return false, WriteTargetMeta(ctx, ws, o.GetObjectKey(), o.GetMeta())
}

// WriteTargetMeta replaces the meta of the target key in its key-value tree.
func WriteTargetMeta(ctx context.Context, ws world.WorldState, key string, meta *TargetMeta) error {
	// Encode the meta.
	data, err := meta.MarshalVT()
	if err != nil {
		return err
	}

	// Open the target and set its meta key in one tree transaction.
	obj, err := world.MustGetObject(ctx, ws, key)
	if err != nil {
		return err
	}
	defer world.ReleaseObjectState(obj)
	_, _, err = world.AccessObjectState(ctx, obj, true, func(bcs *block.Cursor) error {
		// Replace the meta key and commit the tree.
		kv, err := block_kvtx.BuildKvTransaction(ctx, bcs, true)
		if err != nil {
			return err
		}
		defer kv.Discard()
		if err := kv.Set(ctx, MetaKey(), data); err != nil {
			return err
		}
		return kv.Commit(ctx)
	})
	return errors.Wrapf(err, "write target %q meta", key)
}

// _ is a type assertion.
var (
	_ world.Operation = (*CreateDashboardOp)(nil)
	_ world.Operation = (*SetTargetMetaOp)(nil)
)
