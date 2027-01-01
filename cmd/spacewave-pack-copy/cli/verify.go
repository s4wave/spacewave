//go:build !js && !wasip1

package packcopy_cli

import (
	"cmp"
	"context"
	"os"
	"os/signal"
	"slices"
	"sync"
	"syscall"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/packcopy"
	packcopy_world "github.com/s4wave/spacewave/db/block/packcopy/world"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_prefixer "github.com/s4wave/spacewave/db/kvtx/prefixer"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/s4wave/spacewave/db/s4db"
	store_kvtx_sqlite "github.com/s4wave/spacewave/db/store/kvtx/sqlite"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	"github.com/sirupsen/logrus"
)

// verifyArgs configures the verify command.
type verifyArgs struct {
	// packs is the directory the target's packs are mirrored into.
	packs string
	// verified says the scratch file is a copy of an earlier pass's.
	verified bool
}

// verifyFlags binds the flags of the verify command.
func (a *Args) verifyFlags(v *verifyArgs) []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{Name: "scratch", Usage: "new scratch file for the pass; never the copy's", Destination: &a.Scratch, Required: true},
		&cli.BoolFlag{
			Name: "verified",
			Usage: "--scratch is a copy of the scratch file of a finished verify of an earlier head, whose faults were all settled; " +
				"read only the blocks that pass did not reach",
			Destination: &v.verified,
		},
		&cli.StringFlag{
			Name: "packs",
			Usage: "directory to mirror the clean store's packs into, whole; " +
				"packs it already holds are not downloaded again, so use a new one before deleting the source",
			Destination: &v.packs,
			Required:    true,
		},
		&cli.StringFlag{Name: "store-id", Usage: "block store id whose pack index the index file holds", Destination: &a.StoreID, Required: true},
		&cli.StringFlag{Name: "target-index", Usage: "the clean store's pack index file, opened read-only", Destination: &a.TargetIndex, Required: true},
		&cli.StringFlag{
			Name:        "source-index",
			Usage:       "pack index file of the store the copy was made from, opened read-only, to find blocks the copy left behind",
			Destination: &a.SourceIndex,
			Required:    true,
		},
		&cli.StringFlag{Name: "index-table", Usage: "table of the pack index file", Value: defaultIndexTable, Destination: &a.IndexTable},
		&cli.StringFlag{
			Name:        "output-account-store",
			Usage:       "the copy's account store, whose child lists are checked, opened read-only",
			Destination: &a.OutputAccountStore,
			Required:    true,
		},
		&cli.StringFlag{Name: "output-account-table", Usage: "KV table of --output-account-store", Value: "kv", Destination: &a.OutputAccountTable},
		&cli.StringFlag{Name: "bucket", Usage: "bucket of the clean store; the key comes from " + keyIDEnv + " and " + keyEnv, Destination: &a.Bucket, Required: true},
		&cli.StringFlag{Name: "endpoint", Usage: "S3 endpoint of the clean store", Value: "https://s3.us-east-005.backblazeb2.com", Destination: &a.Endpoint},
		&cli.StringFlag{Name: "region", Usage: "S3 region of the clean store", Value: "us-east-005", Destination: &a.Region},
		&cli.StringFlag{Name: "target-prefix", Usage: "key prefix of the clean store", Destination: &a.TargetPrefix, Required: true},
		&cli.StringSliceFlag{Name: "root", Usage: "block the copy was made from, as a b58 ref; repeat for each", Destination: &a.Roots},
		&cli.StringFlag{
			Name:        "type-listing",
			Usage:       "World object type listing saved for the same head, which saves looking up its objects",
			Destination: &a.TypeListing,
		},
		&cli.StringFlag{Name: "holes", Usage: "list to write of each fault, by block", Value: "faults.txt", Destination: &a.Holes},
		&cli.StringFlag{
			Name:        "accept-holes",
			Usage:       "faults to allow, as lines of an earlier list, such as blocks confirmed missing from the source",
			Destination: &a.AcceptHoles,
		},
		&cli.StringFlag{Name: "store", Usage: "block store name in that list", Value: "hyperline-world", Destination: &a.Store},
	}
}

// runVerify proves the clean store from its own packs, index and child lists.
// It reads nothing else of the copy's, and fails unless every block the roots
// reach is present and whole, with the refs its bytes name.
func (a *Args) runVerify(v *verifyArgs) error {
	// Stop on a signal.
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	le := logrus.NewEntry(logrus.StandardLogger())

	// Start from nothing, as a resumed pass forgets the faults of the last,
	// unless the caller has settled them.
	_, err := os.Stat(a.Scratch)
	if err == nil && !v.verified {
		return errors.Errorf("--scratch %s exists; give a new file, or --verified", a.Scratch)
	}
	if err != nil && (v.verified || !os.IsNotExist(err)) {
		return errors.Wrap(err, "find --scratch")
	}
	scratch, err := s4db.Open(a.Scratch, s4db.Options{})
	if err != nil {
		return err
	}
	defer scratch.Close()

	// Read the accepted faults before the new list replaces an old one. Only a
	// lost block is safe to accept: any other fault may hide a lost block that
	// no line names.
	accepted, err := readHoles(a.AcceptHoles, packcopy.ReasonMissing, packcopy.ReasonCorrupt)
	if err != nil {
		return errors.Wrap(err, "read --accept-holes")
	}

	// Mirror the packs.
	objects, err := a.targetClient()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(v.packs, 0o700); err != nil {
		return err
	}
	mirrored, err := packcopy.MirrorPacks(ctx, objects, a.Bucket, a.TargetPrefix, v.packs)
	if err != nil {
		return errors.Wrap(err, "mirror the packs")
	}
	le.WithFields(logrus.Fields{"packs": mirrored.Packs, "fetched": mirrored.Fetched, "bytes": mirrored.Bytes}).Info("mirrored the packs")

	// Open the copy as its owner would find it.
	readOnly := store_kvtx_sqlite.Pragmas{ReadOnly: true}
	index, err := store_kvtx_sqlite.OpenWithPragmas(ctx, a.TargetIndex, cmp.Or(a.IndexTable, defaultIndexTable), readOnly)
	if err != nil {
		return errors.Wrap(err, "open --target-index")
	}
	defer index.Close()

	// Open the child lists and the mirrored packs.
	lists, err := store_kvtx_sqlite.OpenWithPragmas(ctx, a.OutputAccountStore, cmp.Or(a.OutputAccountTable, "kv"), readOnly)
	if err != nil {
		return errors.Wrap(err, "open --output-account-store")
	}
	defer lists.Close()
	packs := localPacksArgs{dir: v.packs}
	target, err := packs.open(le, kvtx_prefixer.NewPrefixer(index, block_store_s3.PackIndexPrefix(a.StoreID)), a.TargetPrefix, nil)
	if err != nil {
		return err
	}
	defer target.close()
	target.strict = true

	// Open the source's index alone, to look up what the copy may lack. The
	// copy's own index would never show that.
	if a.SourceIndex == a.TargetIndex {
		return errors.New("--source-index is the copy's own index; give the index the copy was made from")
	}
	sourceIndex, err := store_kvtx_sqlite.OpenWithPragmas(ctx, a.SourceIndex, cmp.Or(a.IndexTable, defaultIndexTable), readOnly)
	if err != nil {
		return errors.Wrap(err, "open --source-index")
	}
	defer sourceIndex.Close()
	source, err := packs.open(le, kvtx_prefixer.NewPrefixer(sourceIndex, block_store_s3.PackIndexPrefix(a.StoreID)), a.TargetPrefix, nil)
	if err != nil {
		return err
	}
	defer source.close()

	// Type the blocks by the World as the copy itself holds it.
	roots, heads, err := a.openRoots(ctx)
	if err != nil {
		return err
	}
	if err := checkStampedRoots(ctx, lists, roots); err != nil {
		return err
	}

	// Refuse an index that is not the source's, which would find nothing left
	// behind.
	if err := requireIndexed(ctx, source.store); err != nil {
		return err
	}
	held, err := source.store.LocateBlocks(ctx, roots)
	if err != nil {
		return err
	}
	if slices.Contains(held, false) {
		return errors.New("--source-index does not place every root; give the index the copy was made from")
	}
	opts := &packcopy.VerifyOptions{
		Roots:  roots,
		Target: target,
		Holder: source.store,
		Placer: target.store,
		Lists:  lists,
		Queue:  kvtx_prefixer.NewPrefixer(scratch, fetchPrefix),
	}
	if a.World != nil {
		typer, err := packcopy_world.NewWithOptions(ctx, le, packcopy.NewSourceStore([]packcopy.Source{target}), heads, a.World.RootTypes, &packcopy_world.Options{
			ListingPath: a.TypeListing,
			Lookup:      true,
		})
		if err != nil {
			return errors.Wrap(err, "type the world")
		}
		defer typer.Close()
		opts.Typer = packcopy.NewHiddenRefs(typer, source.store)
	}

	// List the faults.
	faults, err := createHolesList(a.Holes, a.Store)
	if err != nil {
		return err
	}
	defer faults.close()
	faults.accepted = accepted
	var listErr error
	var once sync.Once
	opts.Fault = func(ref *block.BlockRef, fault string) {
		if err := faults.add(ref, fault); err != nil {
			once.Do(func() { listErr = err })
		}
	}

	// Check every block.
	opts.Progress = func(p packcopy.VerifyResult) {
		le.WithFields(verifyFields(&p)).Info("batch verified")
	}
	result, err := packcopy.Verify(ctx, opts)
	if result != nil {
		le.WithFields(verifyFields(result)).WithField("complete", err == nil).Info("verify finished")
	}
	if err == nil {
		err = cmp.Or(listErr, faults.sync())
	}
	if err != nil {
		return err
	}

	// Refuse a copy with any fault that was not accepted.
	if refused := faults.refusedCount(); refused != 0 {
		return errors.Errorf("the copy is not whole: %d faults not in --accept-holes, among %d faults, %d undecoded and absent blocks %v",
			refused, result.Faults, result.Undecoded, result.Absent)
	}
	return nil
}

// checkStampedRoots refuses to verify a copy from other roots than the ones its
// account store is stamped with, which are what its owner will hold.
func checkStampedRoots(ctx context.Context, lists kvtx.Store, roots []*block.BlockRef) error {
	// Read the stamp.
	stamped, err := volume_kvtx.RebuiltRoots(ctx, lists)
	if err != nil {
		return errors.Wrap(err, "read the stamped roots")
	}
	if len(stamped) == 0 {
		return errors.New("the account store is not finished; run copy --finish first")
	}

	// Compare the two sets.
	keys := func(refs []*block.BlockRef) []string {
		out := make([]string, len(refs))
		for i, ref := range refs {
			out[i] = string(packfile.BlockKey(ref.GetHash()))
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	if !slices.Equal(keys(stamped), keys(roots)) {
		return errors.Errorf("the account store is stamped with other roots: it holds %d and %d were given", len(stamped), len(roots))
	}
	return nil
}

// verifyFields describes a verify result.
func verifyFields(p *packcopy.VerifyResult) logrus.Fields {
	fields := logrus.Fields{
		"blocks":    p.Blocks,
		"undecoded": p.Undecoded,
		"faults":    p.Faults,
		"queued":    p.Queued,
	}
	for reason, count := range p.Absent {
		fields["absent-"+reason] = count
	}
	return fields
}
