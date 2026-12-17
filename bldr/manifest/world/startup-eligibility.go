package bldr_manifest_world

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/aperturerobotics/cayley/quad"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
)

// StartupManifestEligibility is the retained startup candidate classification.
type StartupManifestEligibility string

const (
	// StartupManifestEligibilityEligible is a readable exact-label candidate.
	StartupManifestEligibilityEligible StartupManifestEligibility = "eligible"
	// StartupManifestEligibilityCompatibleLegacy is a readable legacy empty-label candidate.
	StartupManifestEligibilityCompatibleLegacy StartupManifestEligibility = "compatible-legacy"
	// StartupManifestEligibilityQuarantined is readable but incompatible with the requested manifest.
	StartupManifestEligibilityQuarantined StartupManifestEligibility = "quarantined"
	// StartupManifestEligibilityIgnored is not a selectable startup manifest for this request.
	StartupManifestEligibilityIgnored StartupManifestEligibility = "ignored"
	// StartupManifestEligibilityUnsafe cannot be read or validated safely.
	StartupManifestEligibilityUnsafe StartupManifestEligibility = "unsafe"
)

// StartupManifestCandidateEligibility describes one retained startup candidate.
type StartupManifestCandidateEligibility struct {
	// ObjectKey is the candidate object key.
	ObjectKey string
	// EdgeLabel is the manifest graph label that reached the candidate.
	EdgeLabel string
	// Eligibility is the candidate classification.
	Eligibility StartupManifestEligibility
	// Reason is a compact diagnostic reason.
	Reason string
	// Intermediate reports that the candidate is a manifest store or bundle
	// that leads to manifests, not a manifest itself.
	Intermediate bool
	// Missing reports that the candidate's manifest blocks are gone from
	// storage, so the candidate can never start.
	Missing bool
	// ManifestID is the candidate manifest ID when known.
	ManifestID string
	// PlatformID is the candidate platform ID when known.
	PlatformID string
	// Rev is the candidate manifest revision when known.
	Rev uint64
	// Manifest is the decoded Manifest when the candidate is readable.
	Manifest *bldr_manifest.Manifest
	// ObjectRef is the candidate object's root reference when known.
	ObjectRef *bucket.ObjectRef
	// ManifestRef is the referenced manifest object when known.
	ManifestRef *bucket.ObjectRef
	// UnmountedBucketID identifies the bucket of an unreadable manifest ref
	// when no store serves that bucket yet. The candidate may become readable
	// once the bucket mounts, without any change to the World.
	UnmountedBucketID string
}

// CollectStartupManifestEligibilityAtRoot reads only the requested executable.
// Catalog references are filtered before opening artifact storage, so an offline
// bucket belonging to another revision cannot block exact-version replay.
// An empty root preserves normal catalog selection.
func CollectStartupManifestEligibilityAtRoot(
	ctx context.Context,
	ws world.WorldState,
	manifestID, manifestRoot string,
	filterPlatformIDs []string,
	objKeys ...string,
) ([]*StartupManifestCandidateEligibility, error) {
	if manifestRoot == "" {
		return CollectStartupManifestEligibilityForManifestID(ctx, ws, manifestID, filterPlatformIDs, objKeys...)
	}
	return collectStartupManifestEligibilityForManifestID(ctx, ws, manifestID, manifestRoot, filterPlatformIDs, objKeys...)
}

// collectStartupManifestEligibilityForManifestID classifies startup manifest
// candidates without mutating the Manifest graph or candidate objects.
func collectStartupManifestEligibilityForManifestID(
	ctx context.Context,
	ws world.WorldState,
	manifestID, manifestRoot string,
	filterPlatformIDs []string,
	objKeys ...string,
) ([]*StartupManifestCandidateEligibility, error) {
	// Collect the manifest graph and its candidate edge labels.
	edges, candidates, err := collectStartupManifestGraph(ctx, ws, manifestID, objKeys...)
	if err != nil {
		return nil, err
	}
	edgeLabels := startupManifestCandidateEdgeLabels(edges, manifestID)
	out := make([]*StartupManifestCandidateEligibility, 0, len(candidates))
	var rootReadErr error
	for _, objKey := range candidates {
		if manifestRoot != "" {
			// Defer an unidentified sibling's read error while looking for the exact executable.
			matched, err := startupManifestCandidateMatchesRoot(ctx, ws, objKey, manifestRoot)
			if err != nil {
				if ctxErr := startupContextError(err); ctxErr != nil {
					return nil, ctxErr
				}
				if rootReadErr == nil {
					rootReadErr = errors.Wrapf(err, "read pinned manifest candidate %s", objKey)
				}
				continue
			}
			if !matched {
				continue
			}
		}
		candidate, err := classifyStartupManifestCandidateEligibility(
			ctx,
			ws,
			objKey,
			edgeLabels[objKey],
			manifestID,
			filterPlatformIDs,
		)
		if err != nil {
			return out, err
		}
		out = append(out, candidate)
	}

	// An unknown root is not proof of absence: preserve the running pin and its retry path.
	if len(out) == 0 && rootReadErr != nil {
		return nil, rootReadErr
	}
	return out, nil
}

// startupManifestCandidateMatchesRoot reads local identity without opening an unrelated executable bucket.
func startupManifestCandidateMatchesRoot(ctx context.Context, ws world.WorldState, objKey, root string) (bool, error) {
	// Intermediate catalog objects never identify an executable.
	objectType, err := getStartupManifestCandidateObjectType(ctx, ws, objKey)
	if err != nil {
		return false, err
	}
	if objectType == ManifestStoreTypeID || objectType == ManifestBundleTypeID {
		return false, nil
	}

	// Signed wrappers identify their referenced executable, while untyped legacy objects may be direct.
	if objectType != ManifestTypeID {
		stored, _, err := lookupManifestRefForStartupEligibility(ctx, ws, objKey)
		if err == nil {
			return stored.GetManifestRef().GetRootRef().GetHash().MarshalString() == root, nil
		}

		// Only bytes that decode as no ManifestRef may be a legacy direct
		// manifest. A storage read failure or cancellation says nothing about
		// the candidate's identity, so it is reported.
		if ctxErr := startupContextError(err); ctxErr != nil {
			return false, ctxErr
		}
		var refused *world.OpRefusedError
		if objectType != "" || !errors.As(err, &refused) {
			return false, err
		}
	}

	// A direct manifest's own root identifies it without reading executable blocks.
	object, err := world.MustGetObject(ctx, ws, objKey)
	if err != nil {
		return false, err
	}
	ref, _, err := object.GetRootRef(ctx)
	world.ReleaseObjectState(object)
	if err != nil {
		return false, err
	}
	return ref.GetRootRef().GetHash().MarshalString() == root, nil
}

// SummarizeStartupManifestEligibility builds a compact status string.
func SummarizeStartupManifestEligibility(candidates []*StartupManifestCandidateEligibility, maxItems int) string {
	// Clamp the item count to the candidate list.
	if len(candidates) == 0 || maxItems == 0 {
		return ""
	}
	if maxItems < 0 || maxItems > len(candidates) {
		maxItems = len(candidates)
	}

	// Summarize the leading candidates.
	items := make([]string, 0, maxItems)
	for _, candidate := range candidates[:maxItems] {
		items = append(items, candidate.Summary())
	}
	summary := strings.Join(items, "; ")
	if remaining := len(candidates) - maxItems; remaining > 0 {
		summary += "; +" + strconv.Itoa(remaining) + " more"
	}
	return summary
}

// Summary returns one compact diagnostic item.
func (c *StartupManifestCandidateEligibility) Summary() string {
	// A nil candidate summarizes as a placeholder.
	if c == nil {
		return "<nil>"
	}

	// Join the candidate fields and optional manifest identity.
	parts := []string{
		c.ObjectKey,
		string(c.Eligibility),
		c.Reason,
	}
	if c.ManifestID != "" {
		parts = append(parts, "manifest_id="+c.ManifestID)
	}
	if c.PlatformID != "" {
		parts = append(parts, "platform_id="+c.PlatformID)
	}
	if c.Rev != 0 {
		parts = append(parts, "rev="+strconv.FormatUint(c.Rev, 10))
	}
	if ref := c.ManifestRef; ref != nil && !ref.GetEmpty() {
		if bucketID := ref.GetBucketId(); bucketID != "" {
			parts = append(parts, "bucket="+bucketID)
		}
		if rootRef := ref.GetRootRef(); !rootRef.GetEmpty() {
			parts = append(parts, "root="+rootRef.MarshalString())
		}
	}
	return strings.Join(parts, " ")
}

// SelectableStartupManifests returns eligible and compatible legacy candidates
// as CollectedManifest values for scheduler selection.
func SelectableStartupManifests(candidates []*StartupManifestCandidateEligibility) []*CollectedManifest {
	out := make([]*CollectedManifest, 0, len(candidates))
	for _, candidate := range candidates {
		if candidate == nil || candidate.Manifest == nil || candidate.ManifestRef == nil {
			continue
		}
		switch candidate.Eligibility {
		case StartupManifestEligibilityEligible, StartupManifestEligibilityCompatibleLegacy:
		default:
			continue
		}
		out = append(out, &CollectedManifest{
			Manifest:    candidate.Manifest,
			ManifestRef: candidate.ManifestRef,
			ManifestKey: candidate.ObjectKey,
		})
	}
	slices.SortStableFunc(out, func(a, b *CollectedManifest) int {
		if a.GetRev() > b.GetRev() {
			return -1
		}
		if a.GetRev() < b.GetRev() {
			return 1
		}
		return strings.Compare(a.ManifestRef.String(), b.ManifestRef.String())
	})
	return out
}

func startupManifestCandidateEdgeLabels(edges []startupManifestGraphEdge, manifestID string) map[string]string {
	// Prefer the exact manifest ID label for each candidate.
	labels := make(map[string]string)
	exactLabel := ""
	if manifestID != "" {
		exactLabel = quad.IRI(manifestID).String()
	}
	for _, edge := range edges {
		current, ok := labels[edge.to]
		if !ok || (exactLabel != "" && current != exactLabel && edge.label == exactLabel) {
			labels[edge.to] = edge.label
		}
	}
	return labels
}

func classifyStartupManifestCandidateEligibilityCore(
	ctx context.Context,
	ws world.WorldState,
	objKey string,
	edgeLabel string,
	expectedManifestID string,
	filterPlatformIDs []string,
) (*StartupManifestCandidateEligibility, error) {
	candidate := &StartupManifestCandidateEligibility{
		ObjectKey: objKey,
		EdgeLabel: edgeLabel,
	}

	objType, err := getStartupManifestCandidateObjectType(ctx, ws, objKey)
	if err != nil {
		if ctxErr := startupContextError(err); ctxErr != nil {
			return nil, ctxErr
		}
		candidate.Eligibility = StartupManifestEligibilityUnsafe
		candidate.Reason = "object-type:" + err.Error()
		return candidate, nil
	}

	switch objType {
	case ManifestStoreTypeID, ManifestBundleTypeID:
		candidate.Eligibility = StartupManifestEligibilityIgnored
		candidate.Reason = "intermediate:" + objType
		candidate.Intermediate = true
		return candidate, nil
	case ManifestTypeID:
		return classifyDirectStartupManifestEligibility(ctx, ws, candidate, expectedManifestID, filterPlatformIDs)
	default:
		return classifyManifestRefStartupEligibility(ctx, ws, candidate, objType, expectedManifestID, filterPlatformIDs)
	}
}

func classifyDirectStartupManifestEligibility(
	ctx context.Context,
	ws world.WorldState,
	candidate *StartupManifestCandidateEligibility,
	expectedManifestID string,
	filterPlatformIDs []string,
) (*StartupManifestCandidateEligibility, error) {
	// Look up the manifest object for the candidate.
	manifest, manifestRef, err := lookupStartupManifestObjectForEligibility(ctx, ws, candidate.ObjectKey)
	if err != nil {
		if ctxErr := startupContextError(err); ctxErr != nil {
			return nil, ctxErr
		}
		candidate.Eligibility = StartupManifestEligibilityUnsafe
		candidate.Reason = "manifest-read:" + err.Error()
		candidate.Missing = errors.Is(err, block.ErrNotFound)
		return candidate, nil
	}
	candidate.Manifest = manifest
	candidate.ManifestRef = manifestRef.Clone()
	if err := validateStartupManifest(ctx, manifest); err != nil {
		candidate.Eligibility = StartupManifestEligibilityUnsafe
		candidate.Reason = "manifest-validate:" + err.Error()
		return candidate, nil
	}
	return classifyReadableStartupManifest(candidate, manifest.GetMeta(), expectedManifestID, filterPlatformIDs), nil
}

func classifyManifestRefStartupEligibility(
	ctx context.Context,
	ws world.WorldState,
	candidate *StartupManifestCandidateEligibility,
	objType string,
	expectedManifestID string,
	filterPlatformIDs []string,
) (*StartupManifestCandidateEligibility, error) {
	// Look up the manifest ref stored on the candidate object.
	manifestRef, objectRef, err := lookupManifestRefForStartupEligibility(ctx, ws, candidate.ObjectKey)
	if err != nil {
		if ctxErr := startupContextError(err); ctxErr != nil {
			return nil, ctxErr
		}
		if objType == "" {
			return classifyUnknownTypedStartupCandidate(ctx, ws, candidate, expectedManifestID, filterPlatformIDs, err)
		}
		candidate.Eligibility = StartupManifestEligibilityUnsafe
		candidate.Reason = "manifest-ref-read:" + err.Error()
		return candidate, nil
	}
	candidate.ObjectRef = objectRef.Clone()
	candidate.ManifestRef = manifestRef.GetManifestRef().Clone()
	if err := validateStartupManifestRef(ctx, manifestRef); err != nil {
		candidate.Eligibility = StartupManifestEligibilityUnsafe
		candidate.Reason = "manifest-ref-validate:" + err.Error()
		return candidate, nil
	}

	// Snapshot the manifest meta fields onto the candidate.
	meta := manifestRef.GetMeta()

	// Write the resolved meta fields and eligibility onto the candidate.
	snapshotMeta := func(eligibility StartupManifestEligibility, reason string) {
		// Apply the snapshot fields to the candidate.
		candidate.ManifestID = meta.GetManifestId()
		candidate.PlatformID = meta.GetPlatformId()
		candidate.Rev = meta.GetRev()
		candidate.Eligibility = eligibility
		candidate.Reason = reason
	}

	// Quarantine a manifest ID mismatch and ignore a filtered platform.
	if expectedManifestID != "" && meta.GetManifestId() != expectedManifestID {
		snapshotMeta(StartupManifestEligibilityQuarantined, "manifest-id-mismatch:"+meta.GetManifestId())
		return candidate, nil
	}
	if len(filterPlatformIDs) != 0 && !slices.Contains(filterPlatformIDs, meta.GetPlatformId()) {
		snapshotMeta(StartupManifestEligibilityIgnored, "platform-filtered:"+meta.GetPlatformId())
		return candidate, nil
	}

	// Read the manifest bundle locally through the manifest ref.
	manifest, err := lookupStartupManifestObjectRefLocalForEligibility(ctx, ws, manifestRef.GetManifestRef())
	if err != nil {
		if ctxErr := startupContextError(err); ctxErr != nil {
			return nil, ctxErr
		}
		snapshotMeta(StartupManifestEligibilityUnsafe, "manifest-ref-unreadable:"+err.Error())
		if errors.Is(err, bucket.ErrBucketNotFound) {
			candidate.UnmountedBucketID = candidate.ManifestRef.GetBucketId()
		}
		return candidate, nil
	}
	candidate.Manifest = manifest
	if !manifest.GetMeta().EqualVT(meta) {
		snapshotMeta(StartupManifestEligibilityUnsafe, "manifest-meta-mismatch")
		return candidate, nil
	}
	if err := validateStartupManifest(ctx, manifest); err != nil {
		snapshotMeta(StartupManifestEligibilityUnsafe, "manifest-validate:"+err.Error())
		return candidate, nil
	}
	return classifyReadableStartupManifest(candidate, meta, expectedManifestID, filterPlatformIDs), nil
}

func classifyUnknownTypedStartupCandidate(
	ctx context.Context,
	ws world.WorldState,
	candidate *StartupManifestCandidateEligibility,
	expectedManifestID string,
	filterPlatformIDs []string,
	refErr error,
) (*StartupManifestCandidateEligibility, error) {
	// Try reading the manifest object and validate it when present.
	manifest, manifestRef, manifestErr := lookupStartupManifestObjectForEligibility(ctx, ws, candidate.ObjectKey)
	if manifestErr == nil && manifest != nil {
		candidate.Manifest = manifest
		candidate.ManifestRef = manifestRef.Clone()
		if err := validateStartupManifest(ctx, manifest); err != nil {
			candidate.Eligibility = StartupManifestEligibilityUnsafe
			candidate.Reason = "manifest-validate:" + err.Error()
			return candidate, nil
		}
		return classifyReadableStartupManifest(candidate, manifest.GetMeta(), expectedManifestID, filterPlatformIDs), nil
	}
	if _, _, bundleErr := LookupManifestBundle(ctx, ws, candidate.ObjectKey); bundleErr == nil {
		candidate.Eligibility = StartupManifestEligibilityIgnored
		candidate.Reason = "intermediate:" + ManifestBundleTypeID
		candidate.Intermediate = true
		return candidate, nil
	}
	candidate.Eligibility = StartupManifestEligibilityUnsafe
	candidate.Reason = "manifest-ref-read:" + errors.Cause(refErr).Error()
	return candidate, nil
}

func classifyReadableStartupManifest(
	candidate *StartupManifestCandidateEligibility,
	meta *bldr_manifest.ManifestMeta,
	expectedManifestID string,
	filterPlatformIDs []string,
) *StartupManifestCandidateEligibility {
	// Copy the manifest meta fields onto the candidate.
	candidate.ManifestID = meta.GetManifestId()
	candidate.PlatformID = meta.GetPlatformId()
	candidate.Rev = meta.GetRev()

	// Quarantine a manifest ID mismatch and ignore a filtered platform.
	if expectedManifestID != "" && candidate.ManifestID != expectedManifestID {
		candidate.Eligibility = StartupManifestEligibilityQuarantined
		candidate.Reason = "manifest-id-mismatch:" + candidate.ManifestID
		return candidate
	}
	if len(filterPlatformIDs) != 0 && !slices.Contains(filterPlatformIDs, candidate.PlatformID) {
		candidate.Eligibility = StartupManifestEligibilityIgnored
		candidate.Reason = "platform-filtered:" + candidate.PlatformID
		return candidate
	}
	if candidate.EdgeLabel == "" && expectedManifestID != "" {
		candidate.Eligibility = StartupManifestEligibilityCompatibleLegacy
		candidate.Reason = "legacy-empty-label"
		return candidate
	}
	candidate.Eligibility = StartupManifestEligibilityEligible
	candidate.Reason = "exact-label"
	return candidate
}
