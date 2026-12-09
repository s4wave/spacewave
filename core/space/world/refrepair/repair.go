//go:build !js

package refrepair

import (
	"bytes"
	"context"
	stderrors "errors"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	bucket_store "github.com/s4wave/spacewave/db/bucket/store"
	"github.com/s4wave/spacewave/db/s4db"
	kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/s4wave/spacewave/db/world/refwalk"
	"github.com/sirupsen/logrus"
)

// Options stands in for what a stopped volume cannot reach offline, and
// selects what more the run measures.
type Options struct {
	// dropLegacySpans releases obsolete replay-span roots instead of walking them.
	DropLegacySpans bool
	// frontRoots also walks the stored lists from every named root, as
	// refRepair.measureFront describes.
	FrontRoots bool
	// frontOut names the file for the front listing, empty to omit it.
	FrontOut string
	// lacksOut names the file for reached refs no read resolves.
	LacksOut string
	// scanUntyped makes the walk scan, as refRepair.scanUntyped describes.
	ScanUntyped bool
	// scanVerify verifies scanned lists, as refRepair.visitScanned describes.
	ScanVerify bool
	// peer reads the blocks the volume lacks, as the serve reads them from
	// the Space's peers. Nil reads the volume alone.
	Peer block.StoreOps
	// peerPath names the directory or stopped Volume supplying missing blocks.
	PeerPath string
	// peerOut names the listing of refs served by the peer.
	PeerOut string
	// histogram counts the walked blocks by type and size when set. The walk
	// then reads every block's bytes, leaves included. The root blocks the
	// Space's bucket names, read before the walk, are not counted.
	Histogram *refwalk.Histogram
}

// Fields formats the repair findings in the command's field table.
func Fields(path string, dryRun bool, res Result) [][2]string {
	// A dry run wrote nothing, so its front is the one the volume has now.
	owed := "Reached blocks the walk still owes"
	if dryRun {
		owed = "Front entries before a repair"
	}

	// Keep graph repairs separate from the volume-wide inventory.
	fields := [][2]string{
		{"Volume", path},
		{"Dry run", strconv.FormatBool(dryRun)},
		{"Spaces", strconv.Itoa(res.Spaces)},
		{"Legacy replay-span roots released", strconv.FormatUint(res.LegacySpansReleased, 10)},
		{"Blocks walked", strconv.FormatUint(res.Blocks, 10)},
		{"Blocks absent", strconv.FormatUint(res.Absent, 10)},
	}
	if res.LacksListing {
		fields = append(fields, [2]string{"Lacks listed", strconv.FormatUint(res.LacksListed, 10)})
	}
	fields = append(fields, [2]string{"Blocks read from the peer", strconv.FormatUint(res.PeerRead, 10)})
	if res.PeerListing {
		fields = append(fields, [2]string{"Peer blocks listed", strconv.FormatUint(res.PeerListed, 10)})
	}
	fields = append(fields, [][2]string{
		{"Blocks undecodable", strconv.FormatUint(res.Undecodable, 10)},
		{"Blocks without a child list", strconv.FormatUint(res.Lacking, 10)},
		{"Children they name", strconv.FormatUint(res.Edges, 10)},
		{"Child lists verified", strconv.FormatUint(res.Rebuild.Verified, 10)},
		{"Child lists written", strconv.FormatUint(res.Rebuild.Rewritten, 10)},
		{"Decoded lists refused for dropping a stored child", strconv.FormatUint(res.Rebuild.Dropped, 10)},
		{owed, strconv.FormatUint(res.Rebuild.Front, 10)},
		{"Payload roots read as blobs", strconv.FormatUint(res.PayloadBlobs, 10)},
		{"Payload roots that are not blobs", strconv.FormatUint(res.NotBlob, 10)},
		{"Old generation settled", strconv.FormatBool(res.Verified)},
		{"Plugin prefix groups", strconv.Itoa(len(res.PluginStores))},
		{"Stored blocks without a child list", strconv.FormatUint(res.Untracked, 10)},
		{"Their bytes", strconv.FormatUint(res.UntrackedBytes, 10)},
	}...)

	// A run that scanned says how the scan compares with the types and lists.
	if res.Scan.On {
		fields = append(fields, ScanFields(res.Scan, res.Rooted)...)
	}

	// A run that walked from the named roots says how much they reach.
	if res.Rooted {
		fields = append(fields,
			[2]string{"Named roots", strconv.Itoa(res.Roots)},
			[2]string{"Listed blocks the named roots reach", strconv.FormatUint(res.RootListed, 10)},
		)
	}

	// List private-state prefix groups and a bounded sample of untracked blocks.
	for _, prefix := range slices.Sorted(maps.Keys(res.PluginStores)) {
		unit := " keys"
		if res.PluginStores[prefix] == 1 {
			unit = " key"
		}
		fields = append(fields, [2]string{"Plugin prefix group", prefix + " (" + strconv.FormatUint(res.PluginStores[prefix], 10) + unit + ")"})
	}
	for _, blk := range res.UntrackedSample {
		fields = append(fields, [2]string{"Listless sample", blk.Ref.MarshalString() + " (" + strconv.FormatUint(blk.Size, 10) + " bytes)"})
	}

	// List the reached blocks the walk still owes, which keep the old
	// generation Open, and the refused reports.
	for _, ref := range res.Rebuild.FrontSample {
		fields = append(fields, [2]string{"Owed sample", ref.MarshalString()})
	}
	var frontTotal uint64
	for _, cause := range slices.Sorted(maps.Keys(res.Front)) {
		front := res.Front[cause]
		frontTotal += front.Count
		fields = append(fields, [2]string{"Owed, " + cause, strconv.FormatUint(front.Count, 10) + " (" + front.Sample.MarshalString() + ")"})
	}
	if res.FrontListed {
		fields = append(fields, [2]string{"Front entries listed", strconv.FormatUint(frontTotal, 10)})
	}
	for _, ref := range res.Rebuild.DroppedSample {
		fields = append(fields, [2]string{"Refused sample", ref.MarshalString()})
	}

	// List the marked lists found wanting and the payload roots that are
	// not blobs.
	fields = append(fields, MarkedFields(res.Rebuild)...)
	for _, ref := range res.NotBlobSample {
		fields = append(fields, [2]string{"Not a blob sample", ref.MarshalString()})
	}

	// Retain the walk's reasons for stopping at an untyped ref, with a sample
	// ref of each.
	for _, reason := range slices.Sorted(maps.Keys(res.Untyped)) {
		untyped := res.Untyped[reason]
		fields = append(fields, [2]string{"Untyped: " + reason, strconv.FormatUint(untyped.Count, 10) + " (" + untyped.Sample.MarshalString() + ")"})
	}
	return fields
}

// MarkedFields formats what the rebuild found comparing the marked lists
// with their blocks' content.
func MarkedFields(res block_gc.ListRebuildResult) [][2]string {
	fields := [][2]string{
		{"Marked lists read", strconv.FormatUint(res.MarkedRead, 10)},
		{"Marked lists matching their content", strconv.FormatUint(res.MarkedMatched, 10)},
		{"Marked lists lacking a decoded child", strconv.FormatUint(res.MarkedLacking, 10)},
		{"Of those, naming a child the decode lacks", strconv.FormatUint(res.MarkedRefused, 10)},
		{"Marked, not decodable", strconv.FormatUint(res.MarkedUndecodable, 10)},
	}
	for _, s := range res.MarkedLackingSample {
		fields = append(fields, [2]string{"Marked lacking sample", s.Ref.MarshalString() + " " + s.Type + " lacks " + s.Missing.MarshalString()})
	}
	for _, s := range res.MarkedUndecodableSample {
		fields = append(fields, [2]string{"Marked, not decodable sample", s.Ref.MarshalString() + " " + s.Type})
	}
	return fields
}

// RepairVolumeRefs walks the Spaces of the stopped volume at path, all of them
// or spaceID alone, typing objects' roots with lookup, and unless dryRun is
// set writes the child lists they reach from the decoded blocks, as the typed
// walk of the settle of the volume's old generation, so the collector can
// settle it once nothing more is owed. It compares the marked lists too, as
// block_gc.ListRebuild describes, and a dry run counts what it would write.
// Once the old generation has left Open the rebuild refuses the volume and
// the run only walks it.
func RepairVolumeRefs(
	ctx context.Context,
	le *logrus.Entry,
	path, spaceID string,
	dryRun bool,
	lookup refwalk.LookupBlockType,
	opts Options,
	storeConf *store_kvtx.Config,
) (_ Result, err error) {
	// Open the optional listing before the walk, so a path that cannot be
	// written fails at once and not after a large Volume's walk. A run that
	// fails removes its partial listing and leaves the path as it was.
	front, err := OpenListing(path, opts.FrontOut, opts.PeerPath, opts.LacksOut, opts.PeerOut)
	if err != nil {
		return Result{}, err
	}
	defer func() { err = stderrors.Join(err, front.Discard()) }()
	lacks, err := OpenListing(path, opts.LacksOut, opts.PeerPath, opts.FrontOut, opts.PeerOut)
	if err != nil {
		return Result{}, err
	}
	defer func() { err = stderrors.Join(err, lacks.Discard()) }()

	// Prepare the peer listing before opening the target for writing.
	listing, err := OpenListing(path, opts.PeerOut, opts.PeerPath, opts.FrontOut, opts.LacksOut)
	if err != nil {
		return Result{}, err
	}
	defer func() { err = stderrors.Join(err, listing.Discard()) }()

	// Open the peer before any possible target upgrade or repair.
	peer, closePeer, err := openRefRepairPeer(ctx, path, opts)
	if err != nil {
		return Result{}, err
	}
	defer func() { err = stderrors.Join(err, closePeer()) }()

	// Attach the listing to verified peer reads.
	var listed *peerListing
	if listing.writer != nil {
		listed = &peerListing{StoreOps: peer, writer: listing.writer, seen: make(map[string]struct{})}
		peer = listed
	}

	// Open the stopped volume, preserving any existing frees=true switch.
	vol, err := OpenStoppedVolume(ctx, le, path, dryRun, PreserveFreesConfig(storeConf), 0)
	if err != nil {
		return Result{}, err
	}
	defer func() { err = stderrors.Join(err, vol.Close()) }()

	// Read the replay cursors of the selected Spaces.
	cursors, err := ReadReplayCursors(ctx, volume_s4db.GetDB(vol), spaceID)
	if err != nil {
		return Result{}, err
	}
	if len(cursors) == 0 {
		return Result{}, errors.New("no replay cursor found for the selected Spaces")
	}

	// Make the repair with what the run measures.
	rr := newRefRepair(le, vol, peer, lookup)
	rr.lacks = lacks.writer
	rr.scanVerify = opts.ScanVerify
	rr.dropLegacySpans = opts.DropLegacySpans
	rr.dryRun = dryRun
	if spaceID == "" {
		rr.walked = make(map[string]struct{})
	}
	defer rr.close()

	// Enable the scan and byte measurements selected for this walk.
	if opts.ScanUntyped {
		rr.scanUntyped()
	}
	if opts.Histogram != nil {
		rr.histogram = opts.Histogram
		rr.walker.KeepBytes()
	}

	// Start the list rebuild, or its dry run, then walk each Space and
	// release the walker.
	if dryRun {
		rr.rebuild = vol.OpenListCheck()
	} else {
		rr.rebuild, err = vol.OpenListRebuild(ctx)
		rr.res.Verified = errors.Is(err, block_gc.ErrListsVerified)
		if err != nil && !rr.res.Verified {
			return Result{}, err
		}
	}
	for _, sc := range cursors {
		if err := rr.walkSpace(ctx, sc); err != nil {
			return Result{}, errors.Wrapf(err, "walk space %s", sc.SpaceID)
		}
	}
	rr.close()
	if opts.ScanUntyped {
		rr.res.Scan.Only = rr.visited.ScannedOnly()
	}

	// Measure the whole volume before applying any of the planned repairs.
	if err := rr.measurePluginStores(ctx, vol); err != nil {
		return Result{}, errors.Wrap(err, "count plugin object-store prefix groups")
	}
	if err := rr.measureUntracked(ctx, vol); err != nil {
		return Result{}, errors.Wrap(err, "measure untracked blocks")
	}

	// Finish the list rebuild, which a dry run only counts.
	if rr.rebuild != nil {
		if rr.res.Rebuild, err = rr.rebuild.Finish(ctx); err != nil {
			return Result{}, errors.Wrap(err, "finish the child list rebuild")
		}
	}

	// Measure and stream the front in the same walk. A Volume past Open
	// has an empty front.
	if rr.rebuild != nil {
		if err := rr.measureFront(ctx, dryRun, opts.FrontRoots, front.writer); err != nil {
			return Result{}, errors.Wrap(err, "measure the front")
		}
	}

	// Publish only complete listings after all walk and measurement work succeeds.
	if err := front.finish(); err != nil {
		return Result{}, err
	}
	if err := lacks.finish(); err != nil {
		return Result{}, err
	}
	if err := listing.finish(); err != nil {
		return Result{}, err
	}
	if listed != nil {
		rr.res.PeerListing = true
		rr.res.PeerListed = uint64(len(listed.seen))
	}
	rr.res.FrontListed = front.writer != nil
	rr.res.LacksListing = lacks.writer != nil
	return rr.res, nil
}

// HistogramFields formats a histogram in the command's field table: the total
// counts, each size class, and each type with its blocks in each size class.
func HistogramFields(h *refwalk.Histogram) [][2]string {
	// Print the total and the blocks and bytes in each size class.
	total := h.Total()
	fields := [][2]string{
		{"Histogram blocks", strconv.FormatUint(total.Blocks, 10)},
		{"Histogram bytes", strconv.FormatUint(total.Bytes, 10)},
		{"Histogram leaves", strconv.FormatUint(total.Leaves, 10)},
	}
	for class := range refwalk.SizeClasses {
		if total.Sizes[class] == 0 {
			continue
		}
		fields = append(fields, [2]string{
			"Size " + refwalk.SizeClassName(class),
			strconv.FormatUint(total.Sizes[class], 10) + " blocks, " + strconv.FormatUint(total.SizeBytes[class], 10) + " bytes",
		})
	}

	// Print each type, most bytes first, with its blocks in each size class,
	// and mark the blocks only guessed to hold a type.
	for _, row := range h.Rows() {
		name := "Type " + row.Type
		if row.Unsure {
			name += ", unconfirmed"
		}
		var b strings.Builder
		b.WriteString(strconv.FormatUint(row.Blocks, 10) + " blocks, " + strconv.FormatUint(row.Bytes, 10) + " bytes, " + strconv.FormatUint(row.Leaves, 10) + " leaves;")
		for class := range refwalk.SizeClasses {
			if row.Sizes[class] != 0 {
				b.WriteString(" " + refwalk.SizeClassName(class) + " " + strconv.FormatUint(row.Sizes[class], 10))
			}
		}
		fields = append(fields, [2]string{name, b.String()})
	}
	return fields
}

// SpaceReplayCursor is the saved replay of one Space.
type SpaceReplayCursor struct {
	// spaceID is the SharedObject the cursor replays.
	SpaceID string
	// cursor is the decoded replay.
	Cursor *space_world.ReplayCursor
}

// ReadReplayCursors reads the replay cursors the account object stores in db
// keep, of spaceID alone when it is set. The local provider keeps local state
// under so/<id>/ls/, the Spacewave provider under so-local/<id>/.
func ReadReplayCursors(ctx context.Context, db *s4db.DB, spaceID string) ([]SpaceReplayCursor, error) {
	// Scan the object stores in one snapshot.
	conf := kvkey.DefaultConfig()
	prefix := slices.Concat(conf.GetPrefix(), conf.GetObjectStorePrefix())
	tx, err := db.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()

	// Decode each cursor key of the selected Spaces.
	var cursors []SpaceReplayCursor
	err = tx.ScanPrefix(ctx, prefix, func(k, v []byte) error {
		// Select the cursor keys of the chosen Spaces.
		id, ok := parseReplayCursorKey(k)
		if !ok || (spaceID != "" && id != spaceID) {
			return nil
		}

		// Decode the cursor.
		cursor := &space_world.ReplayCursor{}
		if err := cursor.UnmarshalVT(v); err != nil {
			return errors.Wrapf(err, "decode replay cursor of space %s", id)
		}
		cursors = append(cursors, SpaceReplayCursor{SpaceID: id, Cursor: cursor})
		return nil
	})
	return cursors, err
}

// parseReplayCursorKey returns the Space ID of a replay cursor key, which ends
// in so/<id>/ls/space-world-replay/cursor or
// so-local/<id>/space-world-replay/cursor.
func parseReplayCursorKey(key []byte) (string, bool) {
	// Strip the cursor suffix and the local provider's state segment.
	rest, ok := bytes.CutSuffix(key, []byte("/space-world-replay/cursor"))
	if !ok {
		return "", false
	}
	rest, local := bytes.CutSuffix(rest, []byte("/ls"))

	// Split the Space ID from the provider segment before it.
	sep := bytes.LastIndexByte(rest, '/')
	if sep < 0 {
		return "", false
	}
	parent, id := rest[:sep], string(rest[sep+1:])
	segment := []byte("so-local")
	if local {
		segment = []byte("so")
	}
	if id == "" || !bytes.Equal(parent, segment) && !bytes.HasSuffix(parent, append([]byte("/"), segment...)) {
		return "", false
	}
	return id, true
}

// PreserveFreesConfig returns a shallow copy of storeConf (or a new Config
// when nil) with PreserveCollectorFrees enabled so offline maintenance opens
// keep an existing frees=true switch intact.
func PreserveFreesConfig(storeConf *store_kvtx.Config) *store_kvtx.Config {
	out := &store_kvtx.Config{}
	if storeConf != nil {
		*out = *storeConf
	}
	out.PreserveCollectorFrees = true
	return out
}

// OpenStoppedVolume opens a stopped s4db volume with the store configuration
// storeConf, nil for the default store configuration, and a block cache of
// cacheBytes, zero for the store's default size.
func OpenStoppedVolume(
	ctx context.Context, le *logrus.Entry, path string, readOnly bool, storeConf *store_kvtx.Config, cacheBytes int64,
) (*volume_s4db.Volume, error) {
	// Refuse a missing file, which the open would create.
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	vol, err := volume_s4db.NewVolume(ctx, le, &volume_s4db.Config{
		Path:          path,
		NoGenerateKey: true,
		NoWriteKey:    true,
		StoreConfig:   storeConf,
		CacheBytes:    cacheBytes,
		ReadOnly:      readOnly,
	})
	if err != nil {
		return nil, errors.Wrap(err, "open volume")
	}

	// Read-only offline operations still require their stopped-volume snapshot.
	// A writable open was already excluded by the engine before initialization.
	if readOnly {
		shared, err := volume_s4db.GetDB(vol).Shared()
		if err == nil && shared {
			err = errors.Errorf("%s is open in another process; stop the daemon first", path)
		}
		if err != nil {
			vol.Close()
			return nil, err
		}
	}

	return vol, nil
}

// FindSpaceBucket returns the one bucket configured in buckets whose ID has
// spaceID as a path segment, as the providers' block store buckets do. It
// reads the bucket configs, which list every configured bucket, including one
// that holds no named root yet.
func FindSpaceBucket(ctx context.Context, buckets bucket_store.Store, spaceID string) (string, error) {
	// List the buckets named for the Space.
	infos, err := buckets.ListBucketInfo(ctx, regexp.MustCompile("(^|/)"+regexp.QuoteMeta(spaceID)+"(/|$)"))
	if err != nil {
		return "", err
	}

	// Require exactly one bucket.
	found := make([]string, 0, len(infos))
	for _, info := range infos {
		found = append(found, info.GetConfig().GetId())
	}
	if len(found) != 1 {
		return "", errors.Errorf("found buckets %v for space %s, expected one", found, spaceID)
	}
	return found[0], nil
}
