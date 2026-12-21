package bldr_manifest_world

import (
	"context"
	"slices"

	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	"github.com/s4wave/spacewave/db/world"
)

// ManifestGroup selects the builds one retain count applies to: the builds of
// one manifest ID, build type and platform. Builds of different groups never
// replace each other.
type ManifestGroup struct {
	// ManifestID is the plugin's manifest ID.
	ManifestID string
	// BuildType is the build type, such as production or development.
	BuildType string
	// PlatformID is the platform the build runs on.
	PlatformID string
}

// ManifestGroupOf returns the group of meta.
func ManifestGroupOf(meta *bldr_manifest.ManifestMeta) ManifestGroup {
	return ManifestGroup{meta.GetManifestId(), meta.GetBuildType(), meta.GetPlatformId()}
}

// SupersededManifests returns the manifests outside the newest retain
// distinct revisions of their group, leaving out each manifest keep reports.
// Builds that share a revision are kept or returned together, so a second
// build of a revision never pushes an older revision out. A retain below one
// keeps every manifest. The result follows the order of manifests.
func SupersededManifests(manifests []*CollectedManifest, retain int, keep func(*CollectedManifest) bool) []*CollectedManifest {
	// Keep everything without a positive count.
	if retain < 1 {
		return nil
	}

	// Find the oldest kept revision of each group.
	revs := make(map[ManifestGroup][]uint64)
	for _, m := range manifests {
		group := ManifestGroupOf(m.Manifest.GetMeta())
		revs[group] = append(revs[group], m.GetRev())
	}
	floor := make(map[ManifestGroup]uint64, len(revs))
	for group, groupRevs := range revs {
		slices.Sort(groupRevs)
		groupRevs = slices.Compact(groupRevs)
		floor[group] = groupRevs[max(len(groupRevs)-retain, 0)]
	}

	// Return each older manifest keep does not claim.
	var superseded []*CollectedManifest
	for _, m := range manifests {
		if m.GetRev() >= floor[ManifestGroupOf(m.Manifest.GetMeta())] {
			continue
		}
		if keep != nil && keep(m) {
			continue
		}
		superseded = append(superseded, m)
	}
	return superseded
}

// LinkedManifests reads the builds of manifestID that objKey links directly,
// the edges a deploy, Forge build, import or StoreManifest writes under the
// manifest ID's label. It does not follow bundles or manifest stores.
//
// Returns the readable builds in object key order and one error for each
// linked object it could not read. A context error stops the read.
func LinkedManifests(ctx context.Context, ws world.WorldState, objKey, manifestID string) ([]*CollectedManifest, []error, error) {
	// List the labeled edges from objKey.
	if objKey == "" || manifestID == "" {
		return nil, nil, errors.New("object key and manifest id are required")
	}
	quads, err := ws.LookupGraphQuads(ctx, NewManifestQuad(objKey, "", manifestID), 0)
	if err != nil {
		return nil, nil, err
	}
	keys := make([]string, 0, len(quads))
	for _, q := range quads {
		key, err := world.GraphValueToKey(q.GetObj())
		if err != nil {
			return nil, nil, err
		}
		keys = append(keys, key)
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)

	// Read each build, reporting the ones that do not read as manifestID.
	var linked []*CollectedManifest
	var unreadable []error
	for _, key := range keys {
		collected, err := lookupCollectedManifest(ctx, ws, key)
		if err != nil {
			if ctxErr := startupContextError(err); ctxErr != nil {
				return nil, nil, ctxErr
			}
			unreadable = append(unreadable, errors.Wrapf(err, "manifests[%s]", key))
			continue
		}
		if id := collected.Manifest.GetMeta().GetManifestId(); id != manifestID {
			unreadable = append(unreadable, errors.Errorf("manifests[%s]: linked as %s but holds %s", key, manifestID, id))
			continue
		}
		linked = append(linked, collected)
	}
	return linked, unreadable, nil
}

// LinkedManifestIDs returns the sorted manifest IDs of the builds objKey links
// directly. Edges to bundles and manifest stores carry no label and are left
// out.
func LinkedManifestIDs(ctx context.Context, ws world.WorldState, objKey string) ([]string, error) {
	// List every manifest edge from objKey.
	if objKey == "" {
		return nil, errors.New("object key is required")
	}
	quads, err := ws.LookupGraphQuads(ctx, NewManifestQuad(objKey, "", ""), 0)
	if err != nil {
		return nil, err
	}

	// Decode each label once.
	ids := make([]string, 0, len(quads))
	for _, q := range quads {
		if q.GetLabel() == "" {
			continue
		}
		id, err := world.GraphValueToKey(q.GetLabel())
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}
