//go:build !js && !wasip1

package packcopy_cli

import (
	"cmp"
	"context"
	"encoding/binary"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/packcopy"
	"github.com/s4wave/spacewave/db/block/packcopy/measurecache"
	packcopy_world "github.com/s4wave/spacewave/db/block/packcopy/world"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	block_store_sftp "github.com/s4wave/spacewave/db/block/store/sftp"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_prefixer "github.com/s4wave/spacewave/db/kvtx/prefixer"
	"github.com/s4wave/spacewave/db/s4db"
	store_kvtx_sqlite "github.com/s4wave/spacewave/db/store/kvtx/sqlite"
	"github.com/sirupsen/logrus"
)

const (
	// sftpPasswordEnv is the name of the variable holding the SFTP password.
	sftpPasswordEnv = "PACK_COPY_SFTP_PASSWORD" //nolint:gosec // the name of a variable, not a password.
	// keyIDEnv is the name of the variable holding the bucket's key id.
	keyIDEnv = "PACK_COPY_KEY_ID"
	// keyEnv is the name of the variable holding the bucket's key.
	keyEnv = "PACK_COPY_KEY"
	// sourceKeyIDEnv holds the optional source S3/B2 key id (defaults to keyIDEnv).
	sourceKeyIDEnv = "PACK_COPY_SOURCE_KEY_ID"
	// sourceKeyEnv holds the optional source S3/B2 key (defaults to keyEnv).
	sourceKeyEnv = "PACK_COPY_SOURCE_KEY"
	// graphDir holds the graph stream under the target prefix.
	graphDir = "graph/"
	// defaultIndexTable is the table of a pack index file.
	defaultIndexTable = "pack_index"
	// defaultSourceRate is the default fixed low B2/S3 source request rate (req/s).
	defaultSourceRate = 4.0
	// defaultSourceGap is the default --source-gap-bytes. A copy's requests
	// are paced, not timed, so a second request costs less than the 500 kB
	// a reader would span to save its latency. On a World whose packs are
	// almost all dead, 16 KiB read a twelfth of the bytes for 13% more
	// requests.
	defaultSourceGap = 16 << 10
)

// Scratch file prefixes. Each view owns every key under its prefix.
var (
	// proofsPrefix holds the proofs.
	proofsPrefix = []byte("proof/")
	// meterKey holds the bytes read from the source, across runs.
	meterKey = []byte("meter/used")
	// targetKey holds the target the proofs describe.
	targetKey = []byte("target")
)

// Args configures the commands.
type Args struct {
	// Scratch is the scratch file.
	Scratch string
	// StoreID is the block store whose pack index the index files hold. The
	// clean store keeps the source's block store id under a new prefix.
	StoreID string
	// SourceIndex is a copy of the source's pack index file, which the source
	// store reads and may add rows to.
	SourceIndex string
	// TargetIndex is the clean store's pack index file, created if missing,
	// which an owner of the clean store opens as it is.
	TargetIndex string
	// IndexTable is the table of both index files.
	IndexTable string
	// Width is the number of target packs indexed at once.
	Width int
	// BudgetBytes is the bytes the source may serve across runs, zero for no
	// limit.
	BudgetBytes uint64

	// SFTPAddr is the source server's host:port.
	SFTPAddr string
	// SFTPUser is the source login.
	SFTPUser string
	// SFTPHostKey pins the source server.
	SFTPHostKey string
	// SFTPConns caps the connections to the source.
	SFTPConns int
	// SFTPRoot is the source directory, relative to the login directory.
	SFTPRoot string
	// SourcePrefix starts the source's keys.
	SourcePrefix string
	// SourceBucket enables reading the source pack store from S3/B2 instead of SFTP.
	SourceBucket string
	// SourceEndpoint is the source S3/B2 endpoint (defaults to Endpoint).
	SourceEndpoint string
	// SourceRegion is the source S3/B2 region (defaults to Region).
	SourceRegion string
	// SourceRate caps source S3/B2 requests per second (stops on first 503 SlowDown).
	SourceRate float64
	// MeasureCache is the path to Step 0's work/measure.db SQLite cache, read first.
	MeasureCache string
	// SourceGap is the widest run of unwanted bytes a source range read spans.
	SourceGap int64
	// OutputAccountStore is the path to the rebuilt SQLite account store populated
	// with preserved h/priv and so/ rows and collector child lists.
	OutputAccountStore string
	// OutputAccountTable is the KV table name of OutputAccountStore.
	OutputAccountTable string

	// Bucket is the target bucket.
	Bucket string
	// Endpoint is the target S3 endpoint.
	Endpoint string
	// Region is the target S3 region.
	Region string
	// TargetPrefix starts the target's keys.
	TargetPrefix string
	// PackMiB bounds one target pack in MiB. Zero uses the store's default.
	PackMiB int64

	// Roots are the blocks to copy, as b58 refs.
	Roots cli.StringSlice
	// UnknownRefs is the file listing blocks whose pack entry lacks true refs.
	UnknownRefs string
	// Frames are block frame files pulled from production.
	Frames cli.StringSlice
	// Holes is the holes list a pass writes.
	Holes string
	// Store identifies the block store in the holes list.
	Store string
	// TypeListing is the World typer's listing file; empty puts it beside
	// the scratch file.
	TypeListing string
	// Reads is the number of reads kept in flight.
	Reads int
	// Uploads is the number of packs written at once.
	Uploads int

	// Volume configures the Volume file sources.
	Volume volumeArgs
	// LocalPacks configures the local replica of the source's packs.
	LocalPacks localPacksArgs
	// FillPacks configures the packs read by hash, such as a block cache.
	FillPacks fillPacksArgs
	// Archive configures the archive peer source.
	Archive archiveArgs
	// World, when set, types the copied blocks by the World roots it names,
	// which the copy also copies.
	World *World
}

// storeFlags binds the flags both commands share.
func (a *Args) storeFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{Name: "scratch", Usage: "scratch file holding the proofs and byte count", Destination: &a.Scratch, Required: true},
		&cli.StringFlag{Name: "store-id", Usage: "block store id whose pack index the index files hold", Destination: &a.StoreID, Required: true},
		&cli.StringFlag{Name: "source-index", Usage: "copy of the source's pack index file; the source store may add rows", Destination: &a.SourceIndex, Required: true},
		&cli.StringFlag{Name: "target-index", Usage: "the clean store's pack index file, created if missing", Destination: &a.TargetIndex, Required: true},
		&cli.StringFlag{Name: "index-table", Usage: "table of both pack index files", Value: defaultIndexTable, Destination: &a.IndexTable},
		&cli.IntFlag{Name: "width", Usage: "target packs indexed at once", Value: 2, Destination: &a.Width},
		&cli.Uint64Flag{Name: "budget-bytes", Usage: "bytes the source may serve across runs; zero has no limit", Destination: &a.BudgetBytes},
		&cli.StringFlag{Name: "sftp-addr", Usage: "source server's host:port (when reading via SFTP)", Destination: &a.SFTPAddr},
		&cli.StringFlag{Name: "sftp-user", Usage: "source login; the password comes from " + sftpPasswordEnv, Destination: &a.SFTPUser},
		&cli.StringFlag{Name: "sftp-host-key", Usage: "source server's host key line or SHA256 fingerprint", Destination: &a.SFTPHostKey},
		&cli.IntFlag{Name: "sftp-conns", Usage: "most SSH connections to the source at once, each carrying many reads", Value: 2, Destination: &a.SFTPConns},
		&cli.StringFlag{Name: "sftp-root", Usage: "source directory holding the source prefix", Destination: &a.SFTPRoot},
		&cli.StringFlag{Name: "source-prefix", Usage: "key prefix of the source's packs", Destination: &a.SourcePrefix},
		&cli.StringFlag{Name: "source-bucket", Usage: "source S3/B2 bucket (alternative to SFTP); credentials from " + sourceKeyIDEnv + "/" + sourceKeyEnv + " or " + keyIDEnv + "/" + keyEnv, Destination: &a.SourceBucket},
		&cli.StringFlag{Name: "source-endpoint", Usage: "source S3/B2 endpoint (defaults to --endpoint)", Destination: &a.SourceEndpoint},
		&cli.StringFlag{Name: "source-region", Usage: "source S3/B2 region (defaults to --region)", Destination: &a.SourceRegion},
		&cli.Float64Flag{Name: "source-rate", Usage: "fixed max requests/sec to the source S3/B2 bucket (stops on first 503 SlowDown)", Value: defaultSourceRate, Destination: &a.SourceRate},
		&cli.StringFlag{Name: "measure-cache", Usage: "Step 0 work/measure.db SQLite cache, resolved before any local snapshot or B2 read", Destination: &a.MeasureCache},
		&cli.Int64Flag{Name: "source-gap-bytes", Usage: "most unwanted bytes a source range read spans to join two blocks; zero uses the price of the source's service", Value: defaultSourceGap, Destination: &a.SourceGap},
		&cli.StringFlag{Name: "output-account-store", Usage: "output SQLite account store to populate with preserved h/priv, so/ rows and collector child lists", Destination: &a.OutputAccountStore},
		&cli.StringFlag{Name: "output-account-table", Usage: "KV table of --output-account-store", Value: "kv", Destination: &a.OutputAccountTable},
		&cli.StringFlag{Name: "bucket", Usage: "target bucket; the key comes from " + keyIDEnv + " and " + keyEnv, Destination: &a.Bucket, Required: true},
		&cli.StringFlag{Name: "endpoint", Usage: "target S3 endpoint", Value: "https://s3.us-east-005.backblazeb2.com", Destination: &a.Endpoint},
		&cli.StringFlag{Name: "region", Usage: "target S3 region", Value: "us-east-005", Destination: &a.Region},
		&cli.StringFlag{Name: "target-prefix", Usage: "key prefix of the clean store", Value: "world/v2/", Destination: &a.TargetPrefix},
		&cli.Int64Flag{Name: "pack-mib", Usage: "most MiB in one target pack, half of it block bytes; zero uses the store's default", Destination: &a.PackMiB},
	}
}

// copyFlags binds the flags of the copy command.
func (a *Args) copyFlags() []cli.Flag {
	return append([]cli.Flag{
		&cli.StringSliceFlag{Name: "root", Usage: "block to copy, as a b58 ref; repeat for each", Destination: &a.Roots},
		&cli.StringFlag{Name: "unknown-refs", Usage: "file listing blocks whose pack entry lacks their true refs", Destination: &a.UnknownRefs},
		&cli.StringSliceFlag{Name: "frames", Usage: "block frame file pulled from production; repeat for each", Destination: &a.Frames},
		&cli.StringFlag{Name: "holes", Usage: "holes list to write, which block-export takes as it is", Value: "holes.txt", Destination: &a.Holes},
		&cli.StringFlag{Name: "store", Usage: "block store name in the holes list", Value: "hyperline-world", Destination: &a.Store},
		&cli.StringFlag{Name: "type-listing", Usage: "World object type listing saved for the next run; default: the scratch path plus .types", Destination: &a.TypeListing},
		&cli.IntFlag{Name: "reads", Usage: "block reads kept in flight", Value: packcopy.DefaultReads, Destination: &a.Reads},
		&cli.IntFlag{Name: "uploads", Usage: "packs uploaded at once; each holds about 100 MiB of memory", Value: 8, Destination: &a.Uploads},
	}, slices.Concat(a.Volume.flags(), a.FillPacks.flags(), a.LocalPacks.flags(), a.Archive.flags())...)
}

// run holds what a command opened.
type run struct {
	// le logs the run.
	le *logrus.Entry
	// scratch is the scratch file.
	scratch *s4db.DB
	// sourceIndex is the source's pack index file.
	sourceIndex store_kvtx_sqlite.Store
	// targetIndex is the target's pack index file.
	targetIndex store_kvtx_sqlite.Store
	// meter counts the source's bytes.
	meter *packcopy.Meter
	// sftp reaches the source when using SFTP.
	sftp *block_store_sftp.Client
	// sourceObjects reaches the source bucket when using S3/B2.
	sourceObjects *block_store_s3.Client
	// sourceLimiter rate-limits and latches on 503 SlowDown for S3/B2 sources.
	sourceLimiter *packcopy.RateLimitedObjectStore
	// objects reaches the target bucket.
	objects *block_store_s3.Client
	// source is the source's pack store.
	source *block_store_s3.PackStore
	// target is the target's pack store.
	target *block_store_s3.PackStore
	// outputAccount is the optional rebuilt SQLite account store.
	outputAccount store_kvtx_sqlite.Store
}

// open opens the scratch file, both index files and both stores.
func (a *Args) open(ctx context.Context) (_ *run, rerr error) {
	// Open the scratch file, closing what opened on a failure.
	r := &run{le: logrus.NewEntry(logrus.StandardLogger())}
	defer func() {
		if rerr != nil {
			r.close()
		}
	}()
	var err error
	if r.scratch, err = s4db.Open(a.Scratch, s4db.Options{}); err != nil {
		return nil, err
	}
	if err := bindTarget(r.scratch, a.Bucket+"\x00"+a.TargetPrefix+"\x00"+a.StoreID); err != nil {
		return nil, err
	}

	// Open the index files. A row of the target index commits after its pack
	// is durable. A lost row is rebuilt from the pack.
	if _, err := os.Stat(a.SourceIndex); err != nil {
		return nil, errors.Wrap(err, "--source-index")
	}
	table := cmp.Or(a.IndexTable, defaultIndexTable)
	if r.sourceIndex, err = store_kvtx_sqlite.OpenWithPragmas(ctx, a.SourceIndex, table, store_kvtx_sqlite.Pragmas{WithoutRowID: true}); err != nil {
		return nil, errors.Wrap(err, "open --source-index")
	}
	pragmas := store_kvtx_sqlite.Pragmas{Sync: store_kvtx_sqlite.SyncFull, WithoutRowID: true}
	if r.targetIndex, err = store_kvtx_sqlite.OpenWithPragmas(ctx, a.TargetIndex, table, pragmas); err != nil {
		return nil, errors.Wrap(err, "open --target-index")
	}
	indexPrefix := block_store_s3.PackIndexPrefix(a.StoreID)

	// Reach the target bucket first so S3/B2 source can share credentials/defaults.
	keyID, key := os.Getenv(keyIDEnv), os.Getenv(keyEnv)
	if keyID == "" || key == "" {
		return nil, errors.Errorf("set %s and %s", keyIDEnv, keyEnv)
	}
	endpoint, insecure := strings.CutPrefix(a.Endpoint, "http://")
	r.objects, err = block_store_s3.BuildClient(&block_store_s3.ClientConfig{
		Endpoint:    strings.TrimPrefix(endpoint, "https://"),
		Region:      a.Region,
		DisableSsl:  insecure,
		Credentials: &block_store_s3.Credentials{AccessKeyId: keyID, SecretAccessKey: key},
	})
	if err != nil {
		return nil, err
	}

	// Reach the source: B2/S3 (rate-limited, stopping on first 503 SlowDown)
	// or SFTP, within its byte budget.
	used, err := readUsed(r.scratch)
	if err != nil {
		return nil, err
	}
	var sourceBucket string
	var sourceStore block_store_s3.ObjectStore
	var sourcePricing *block_store_s3.Pricing
	switch {
	case a.SourceBucket != "":
		srcKeyID := cmp.Or(os.Getenv(sourceKeyIDEnv), keyID)
		srcKey := cmp.Or(os.Getenv(sourceKeyEnv), key)
		srcEndpointRaw := cmp.Or(a.SourceEndpoint, a.Endpoint)
		srcEndpoint, srcInsecure := strings.CutPrefix(srcEndpointRaw, "http://")
		r.sourceObjects, err = block_store_s3.BuildClient(&block_store_s3.ClientConfig{
			Endpoint:    strings.TrimPrefix(srcEndpoint, "https://"),
			Region:      cmp.Or(a.SourceRegion, a.Region),
			DisableSsl:  srcInsecure,
			Credentials: &block_store_s3.Credentials{AccessKeyId: srcKeyID, SecretAccessKey: srcKey},
		})
		if err != nil {
			return nil, errors.Wrap(err, "build source s3 client")
		}
		r.sourceLimiter = packcopy.NewRateLimitedObjectStore(r.sourceObjects, a.SourceRate)
		sourceStore = r.sourceLimiter
		sourceBucket = a.SourceBucket
		sourcePricing = block_store_s3.PricingForEndpoint(srcEndpointRaw)
	case a.SFTPAddr != "":
		r.sftp, err = block_store_sftp.NewClient(block_store_sftp.Config{
			Addr:     a.SFTPAddr,
			User:     a.SFTPUser,
			Password: os.Getenv(sftpPasswordEnv),
			HostKey:  a.SFTPHostKey,
			Conns:    a.SFTPConns,
		})
		if err != nil {
			return nil, err
		}
		sourceStore = r.sftp
		sourceBucket = a.SFTPRoot
	default:
		return nil, errors.New("specify either --source-bucket (S3/B2) or --sftp-addr (SFTP)")
	}
	r.meter = packcopy.NewMeter(sourceStore, a.BudgetBytes, used)

	// The source reads its blocks from the index alone: a listing of every
	// pack would cost hours, and each pass takes a fresh copy of the index.
	// Pass the source endpoint's pricing explicitly because r.meter wraps the
	// underlying S3 client, so PackStore would otherwise fall back to AWS S3's
	// prices when --source-gap-bytes is zero.
	r.source = block_store_s3.NewPackStore(r.le, r.meter, sourceBucket, a.SourcePrefix, &block_store_s3.PackStoreOptions{
		KeepPacks:  true,
		Index:      kvtx_prefixer.NewPrefixer(r.sourceIndex, indexPrefix),
		SoleWriter: true,
		Pricing:    sourcePricing,
		BatchGap:   a.SourceGap,
		// Fetch only the requested block bytes on non-indexed fallbacks.
		ExactReads: true,
	})

	// Reach the target. Tail merges stay off: they delete a pack, and a proof
	// must keep meaning its blocks are durable.
	r.target = block_store_s3.NewPackStore(r.le, r.objects, a.Bucket, a.TargetPrefix, &block_store_s3.PackStoreOptions{
		KeepPacks:    true,
		Index:        kvtx_prefixer.NewPrefixer(r.targetIndex, indexPrefix),
		SoleWriter:   true,
		MaxPackBytes: a.PackMiB << 20,
	})

	// Open the optional rebuilt SQLite account store.
	if a.OutputAccountStore != "" {
		acctTable := cmp.Or(a.OutputAccountTable, "kv")
		acctPragmas := store_kvtx_sqlite.Pragmas{Sync: store_kvtx_sqlite.SyncFull, WithoutRowID: true}
		if r.outputAccount, err = store_kvtx_sqlite.OpenWithPragmas(ctx, a.OutputAccountStore, acctTable, acctPragmas); err != nil {
			return nil, errors.Wrap(err, "open --output-account-store")
		}
	}
	return r, nil
}

// close releases what open opened, saving the byte count.
func (r *run) close() {
	// Close the stores, then their connections and index files.
	if r.target != nil {
		r.target.Close()
	}
	if r.source != nil {
		r.source.Close()
	}
	if r.sftp != nil {
		r.sftp.Close()
	}
	for _, index := range []store_kvtx_sqlite.Store{r.targetIndex, r.sourceIndex, r.outputAccount} {
		if index != nil {
			_ = index.Close()
		}
	}

	// Save the byte count and close the scratch file.
	if r.scratch != nil {
		if r.meter != nil {
			if err := writeUsed(r.scratch, r.meter.Used()); err != nil {
				r.le.WithError(err).Warn("save source byte count")
			}
		}
		_ = r.scratch.Close()
	}
}

// indexTarget indexes the target packs its index lacks, such as the last
// pack of a run killed before its rows committed.
func (a *Args) indexTarget(ctx context.Context, r *run) error {
	start := time.Now()
	if err := r.target.BuildIndex(ctx, a.Width, nil); err != nil {
		return errors.Wrap(err, "index target")
	}
	r.le.WithField("took", time.Since(start).String()).Info("target index current")
	return nil
}

// runCopy runs one pass.
func (a *Args) runCopy(*cli.Context) error {
	// Stop on a signal. The walk drains and its last pack still lands.
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	r, err := a.open(ctx)
	if err != nil {
		return err
	}
	defer r.close()
	if err := a.indexTarget(ctx, r); err != nil {
		return err
	}

	// Parse the roots.
	values := a.Roots.Value()
	roots := make([]*block.BlockRef, len(values))
	for i, value := range values {
		if roots[i], err = block.UnmarshalBlockRefB58(value); err != nil {
			return errors.Wrap(err, "parse --root")
		}
	}

	// Read the World roots, which the copy also copies.
	var heads []*bucket.ObjectRef
	if a.World != nil {
		if heads, err = a.World.Heads(ctx); err != nil {
			return errors.Wrap(err, "read the world roots")
		}
		for _, head := range heads {
			if !head.GetRootRef().GetEmpty() {
				roots = append(roots, head.GetRootRef())
			}
		}
	}
	if len(roots) == 0 {
		return errors.New("no root to copy: give --root or a World")
	}

	// Write target packs in default-on graph order (writer.PackGraph).
	block_store_s3.SetPackGraphOrder(true)

	// Build the sources in cache-first order: measure.db cache (write-through
	// when writable), local Volume snapshots, remote packs (B2/S3 or SFTP),
	// frames, then archive peers.
	opened, err := a.openSources(ctx, r)
	if err != nil {
		return err
	}
	defer opened.close()

	// Type the blocks by the World read through the same sources, so a block
	// a source serves without its refs is decoded rather than left a hole.
	var typer packcopy.Typer
	if a.World != nil {
		listing := a.TypeListing
		if listing == "" {
			listing = a.Scratch + ".types"
		}
		wt, err := packcopy_world.NewWithOptions(ctx, r.le, packcopy.NewSourceStore(opened.sources), heads, a.World.RootTypes, &packcopy_world.Options{
			Stats:       opened.stats,
			ListingPath: listing,
		})
		if ferr := opened.flush(); ferr != nil {
			r.le.WithError(ferr).Warn("flush measure cache after typing")
		}
		if err != nil {
			return errors.Wrap(err, "type the world")
		}
		// An object of a type that failed to list would become a hole
		// before any pack is written; stop so a rerun can list it.
		if failed := wt.FailedTypes(); len(failed) != 0 {
			return errors.Errorf("listing %d of %d object types failed, first %s; nothing was copied", len(failed), len(a.World.RootTypes), failed[0])
		}
		typer = wt
	}

	// Preserve h/priv and so/ rows into the rebuilt SQLite account store.
	if r.outputAccount != nil {
		if files := a.Volume.files.Value(); len(files) > 0 {
			srcAcct, closeSrcAcct, err := a.Volume.openFile(ctx, files[0])
			if err != nil {
				return errors.Wrap(err, "open account snapshot for h/priv and so/ preservation")
			}
			preserved, perr := packcopy.PreserveAccountRows(ctx, srcAcct, r.outputAccount)
			_ = closeSrcAcct()
			if perr != nil {
				return perr
			}
			r.le.WithField("rows", preserved).Info("preserved h/priv and so/ rows into output account store")
		}
	}

	// Write the holes list afresh: it records what this pass could not serve.
	// A resumed pass lists again each hole an earlier run found, because the
	// blocks above a hole stay unproven and the walk reaches it again.
	holes, err := createHolesList(a.Holes, a.Store)
	if err != nil {
		return err
	}
	defer holes.close()

	// Record collector child lists in the output account store before each pack.
	var beforeWrite func(context.Context, []*block.PutBatchEntry) error
	if r.outputAccount != nil {
		beforeWrite = func(ctx context.Context, batch []*block.PutBatchEntry) error {
			return packcopy.RecordChildLists(ctx, r.outputAccount, batch)
		}
	}

	// Run the pass, saving the byte count with each pack.
	result, err := packcopy.Copy(ctx, &packcopy.Options{
		Roots:       roots,
		Target:      r.target,
		Sources:     opened.sources,
		Proofs:      kvtx_prefixer.NewPrefixer(r.scratch, proofsPrefix),
		Graph:       packcopy.NewGraphStream(r.objects, a.Bucket, a.TargetPrefix+graphDir),
		Holes:       holes.add,
		Typer:       typer,
		Reads:       a.Reads,
		Uploads:     a.Uploads,
		BeforeWrite: beforeWrite,
		Progress: func(p packcopy.Result) {
			// Save the byte count and the holes found so far, so a crash
			// keeps both as of this pack.
			if werr := writeUsed(r.scratch, r.meter.Used()); werr != nil {
				r.le.WithError(werr).Warn("save source byte count")
			}
			if herr := holes.sync(); herr != nil {
				r.le.WithError(herr).Warn("sync the holes list")
			}

			// Report the pack with the source counters.
			fields := resultFields(&p)
			maps.Copy(fields, opened.stats())
			r.le.WithFields(fields).Info("pack written")
		},
	})
	if ferr := holes.sync(); ferr != nil && err == nil {
		err = ferr
	}
	if result != nil {
		fields := resultFields(result)
		fields["used"] = r.meter.Used()
		maps.Copy(fields, opened.stats())
		r.le.WithFields(fields).Info("pass finished")
	}
	return err
}

// openedSources holds the cache-first source chain, its write-through cache
// handle, remote wrappers for stats, and cleanup closure.
type openedSources struct {
	// sources is the ordered source chain passed to SourceStore and Copy.
	sources []packcopy.Source
	// measureCache is the local SQLite cache, nil when --measure-cache is unset.
	measureCache *measurecache.Source
	// fill is the packs read by hash, nil when --fill-packs is unset.
	fill *fillPacks
	// local is the local replica of the source's packs, nil when
	// --local-packs is unset.
	local *localPacks
	// source is the source bucket's pack store, whose span reuse is reported.
	source *block_store_s3.PackStore
	// remotes are the wrapped remote sources whose read counts are reported.
	remotes []*packcopy.WriteThroughSource
	// limiter is the S3/B2 request rate limiter, nil for SFTP.
	limiter *packcopy.RateLimitedObjectStore
	// closeFn closes every opened source in reverse order.
	closeFn func()
}

// flush commits any buffered write-through blocks to the measure cache.
func (o *openedSources) flush() error {
	if o == nil || o.measureCache == nil {
		return nil
	}
	return o.measureCache.Flush()
}

// close flushes and closes every opened source.
func (o *openedSources) close() {
	if o != nil && o.closeFn != nil {
		o.closeFn()
	}
}

// stats returns cache hit/miss/write and remote read/request fields for logs.
func (o *openedSources) stats() logrus.Fields {
	// Return empty fields when no sources are open.
	fields := logrus.Fields{}
	if o == nil {
		return fields
	}

	// Report measure cache hit, miss and write-through counts.
	if o.measureCache != nil {
		fields["cache-hits"] = o.measureCache.Hits()
		fields["cache-misses"] = o.measureCache.Misses()
		if o.measureCache.Writable() {
			fields["cache-written"] = o.measureCache.Written()
		}
	}

	// Sum remote block reads, bytes and S3/B2 request counts.
	var remoteReads, remoteBytes uint64
	for _, rem := range o.remotes {
		remoteReads += rem.Reads()
		remoteBytes += rem.Bytes()
	}
	fields["remote-reads"] = remoteReads
	fields["remote-bytes"] = remoteBytes
	if o.limiter != nil {
		fields["remote-reqs"] = o.limiter.Requests()
	}

	// Report the bucket blocks cut from held spans without a request, and
	// the local replica's hits, which are not cache hits.
	if o.source != nil {
		fields["remote-spanned"] = o.source.ReadCounts().Spanned
	}
	if o.fill != nil {
		maps.Copy(fields, o.fill.fields())
	}
	if o.local != nil {
		maps.Copy(fields, o.local.fields())
	}
	return fields
}

// openSources builds the source list in cache-first order and wraps remote
// sources (B2/S3 or SFTP, frames, and archive peers) to tee verified blocks
// into the writable measure cache when present.
func (a *Args) openSources(ctx context.Context, r *run) (*openedSources, error) {
	// Open the measure.db cache first so cached blocks never hit B2. Open
	// writable when file permissions allow it; never write to a read-only file.
	var sources []packcopy.Source
	var measureCache *measurecache.Source
	var cachePutter packcopy.BlockPutter
	if a.MeasureCache != "" {
		var err error
		measureCache, err = measurecache.OpenWritable(ctx, a.MeasureCache)
		if err != nil {
			if _, statErr := os.Stat(a.MeasureCache); statErr == nil {
				measureCache, err = measurecache.Open(ctx, a.MeasureCache)
			}
		}
		if err != nil {
			return nil, err
		}
		if measureCache.Writable() {
			cachePutter = measureCache
		}
		r.le.WithFields(logrus.Fields{
			"edges-by-parent": measureCache.EdgesByParent(),
			"writable":        measureCache.Writable(),
		}).Info("opened the measure cache")
		sources = append(sources, measureCache)
	}
	closeCache := func() {
		if measureCache != nil {
			if err := measureCache.Close(); err != nil {
				r.le.WithError(err).Warn("close measure cache")
			}
		}
	}

	// Open the local Volume account-store snapshots next.
	volSources, closeVolumes, err := a.Volume.open(ctx)
	if err != nil {
		closeCache()
		return nil, err
	}
	sources = append(sources, volSources...)

	// Read the list of blocks whose pack entry lacks their true refs.
	var unknown *packcopy.UnknownRefs
	if a.UnknownRefs != "" {
		list, err := os.Open(a.UnknownRefs)
		if err != nil {
			closeVolumes()
			closeCache()
			return nil, err
		}
		unknown, err = packcopy.NewUnknownRefs(r.source, list)
		_ = list.Close()
		if err != nil {
			closeVolumes()
			closeCache()
			return nil, err
		}
	}

	// Read the fill packs by hash before anything the source index places.
	// Like the replica's, their blocks are not teed into the measure cache.
	fill, err := a.FillPacks.open(ctx, r.le, unknown)
	if err != nil {
		closeVolumes()
		closeCache()
		return nil, err
	}
	closeFill := func() {
		if fill != nil {
			fill.close()
		}
	}
	if fill != nil {
		sources = append(sources, fill)
	}

	// Read the local replica of the source's packs before the bucket. Its
	// blocks are not teed into the measure cache, since the replica stays.
	sourceIndex := kvtx_prefixer.NewPrefixer(r.sourceIndex, block_store_s3.PackIndexPrefix(a.StoreID))
	local, err := a.LocalPacks.open(r.le, sourceIndex, a.SourcePrefix, unknown)
	if err != nil {
		closeFill()
		closeVolumes()
		closeCache()
		return nil, err
	}
	closeLocal := func() {
		if local != nil {
			local.close()
		}
	}
	if local != nil {
		sources = append(sources, local)
	}

	// Wrap remote sources to tee verified blocks into the measure cache.
	var remotes []*packcopy.WriteThroughSource
	wrapRemote := func(src packcopy.Source) packcopy.Source {
		wt := packcopy.NewWriteThroughSource(src, cachePutter)
		remotes = append(remotes, wt)
		return wt
	}

	// Mark the listed blocks in the remote packs (B2/S3 or SFTP).
	var packs packcopy.Source = r.source
	if unknown != nil {
		packs = unknown
	}
	sources = append(sources, wrapRemote(packs))

	// Add the pulled blocks.
	frames, err := packcopy.OpenFrameStore(a.Frames.Value())
	if err != nil {
		closeLocal()
		closeFill()
		closeVolumes()
		closeCache()
		return nil, err
	}
	sources = append(sources, wrapRemote(frames))

	// Add the archive peers, which answer last.
	archives, closeArchives, err := a.Archive.open(ctx, r.le)
	if err != nil {
		frames.Close()
		closeLocal()
		closeFill()
		closeVolumes()
		closeCache()
		return nil, err
	}
	for _, arch := range archives {
		sources = append(sources, wrapRemote(arch))
	}

	// Return the sources and the counts the progress log reports.
	return &openedSources{
		sources:      sources,
		measureCache: measureCache,
		fill:         fill,
		local:        local,
		source:       r.source,
		remotes:      remotes,
		limiter:      r.sourceLimiter,
		closeFn: func() {
			// Close the sources from last to first.
			closeArchives()
			frames.Close()
			closeLocal()
			closeFill()
			closeVolumes()
			closeCache()
		},
	}, nil
}

// resultFields describes a result.
func resultFields(r *packcopy.Result) logrus.Fields {
	fields := logrus.Fields{
		"read":     r.Read,
		"bytes":    r.ReadBytes,
		"held":     r.Held,
		"written":  r.Written,
		"packs":    r.Packs,
		"proven":   r.Proven,
		"complete": r.Complete,
	}
	for reason, count := range r.Holes {
		fields["holes-"+reason] = count
	}
	return fields
}

// bindTarget records the target the scratch file's proofs describe on its
// first run, and refuses another target: a proof says a block is durable in one
// target, so trusting it for another would skip every block it covers.
func bindTarget(store kvtx.Store, target string) error {
	// Open a write transaction.
	ctx := context.Background()
	tx, err := store.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer tx.Discard()

	// Compare the recorded target, or record this one.
	data, found, err := tx.Get(ctx, targetKey)
	if err != nil {
		return err
	}
	if found {
		if string(data) != target {
			return errors.New("--scratch holds proofs for another bucket, prefix or store id; use a new scratch file")
		}
		return nil
	}
	if err := tx.Set(ctx, targetKey, []byte(target)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// readUsed returns the bytes earlier runs read from the source.
func readUsed(store kvtx.Store) (uint64, error) {
	// Open a read transaction.
	ctx := context.Background()
	tx, err := store.NewTransaction(ctx, false)
	if err != nil {
		return 0, err
	}
	defer tx.Discard()

	// Read the count, zero on a first run.
	data, found, err := tx.Get(ctx, meterKey)
	if err != nil || !found {
		return 0, err
	}
	used, _ := binary.Uvarint(data)
	return used, nil
}

// writeUsed saves the bytes read from the source.
func writeUsed(store kvtx.Store, used uint64) error {
	// Open a write transaction.
	ctx := context.Background()
	tx, err := store.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer tx.Discard()

	// Save the count.
	if err := tx.Set(ctx, meterKey, binary.AppendUvarint(nil, used)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// _ checks measurecache.Source satisfies packcopy's batch, local and putter
// contracts without introducing an import cycle with packcopy tests.
var (
	_ packcopy.BatchSource = (*measurecache.Source)(nil)
	_ packcopy.LocalSource = (*measurecache.Source)(nil)
	_ packcopy.BlockPutter = (*measurecache.Source)(nil)
)
