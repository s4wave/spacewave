// Package space_backup copies a Space's checkpointed World into append-only
// packs on a backup destination, then publishes a sealed index of its roots.
// Local proofs commit only after their packs are durable, and an index is
// written only after every block its roots reach is proven. A pass never
// deletes a remote object and never writes the source World.
package space_backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/packcopy"
	packcopy_world "github.com/s4wave/spacewave/db/block/packcopy/world"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_prefixer "github.com/s4wave/spacewave/db/kvtx/prefixer"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/sirupsen/logrus"
)

// proofStamp marks the proofs and the indexes of passes that read each block's
// children from its bytes. A pass before that marked its proofs 1 and its index
// not at all, and followed the recorded list of a block without a known type. Such
// a list may lack a child, so neither counts.
const proofStamp = 2

// MaxReportedHoles bounds the holes an incomplete pass lists.
const MaxReportedHoles = 16

// backupReadAheadBytes bounds the reorder buffer of a Space backup pass, which
// reads from a local block store and uploads one pack at a time.
const backupReadAheadBytes = 4 << 20

// Local rows of one destination's namespace:
//
//   - published: the Published record of the newest index.
//   - binding: the Binding naming the generation in use.
//   - gen/<generation>/proofs/...: the packcopy proofs.
//   - gen/<generation>/index/...: the PackStore's local index.
var (
	publishedKey     = []byte("published")
	bindingKey       = []byte("binding")
	proofsPrefix     = []byte("proofs/")
	indexPrefix      = []byte("index/")
	indexEntryPrefix = []byte("e/")
	errStopScan      = errors.New("stop scan")
)

// OpenTarget opens the destination's append-only pack store over the local
// index view, with the object store it writes to. The release closes the
// pack store and never deletes.
type OpenTarget func(ctx context.Context, index kvtx.Store) (*block_store_s3.PackStore, block_store_s3.ObjectStore, func(), error)

// Pass is one backup pass of a Space to one destination.
type Pass struct {
	// Log receives progress. It never receives keys or credentials.
	Log *logrus.Entry
	// Snapshot is the checkpointed World root and the retained roots to copy.
	Snapshot *Snapshot
	// Source reads the Space's block store.
	Source block.StoreOps
	// Local is the device-local store holding every destination's rows.
	Local kvtx.Store
	// Destination identifies the backend, the folder and the Space. Its
	// rows live in a namespace of Local named by its hash.
	Destination string
	// Prefix is the key prefix of the backup's objects at the destination.
	// OpenTarget opens its pack store at the same prefix.
	Prefix string
	// Pin holds the snapshot's roots for the length of the pass, nil when
	// the caller holds them. It is called only when the roots changed.
	Pin func(ctx context.Context) error
	// Open opens the destination, only after the unchanged-roots check.
	Open OpenTarget
	// RootTypes decodes object roots whose refs the source did not record.
	RootTypes packcopy_world.RootTypes
	// ProviderAccountID is the account the index is sealed for.
	ProviderAccountID string
	// EntityID is the account entity whose keypairs receive the index.
	EntityID string
	// Recipients are the entity's public keys.
	Recipients []crypto.PubKey
}

// Namespace returns the prefix of the local rows of a destination.
func Namespace(destination string) []byte {
	sum := sha256.Sum256([]byte(destination))
	return []byte("space-backup/" + hex.EncodeToString(sum[:]) + "/")
}

// IndexKey returns the key of an index object below the backup's prefix. The
// seqno is zero padded so the keys sort in seqno order.
func IndexKey(prefix string, seqno uint64) string {
	return fmt.Sprintf("%ssnapshots/%020d-%s", prefix, seqno, ulid.NewULID())
}

// Run runs the pass. It returns up to date with no call to the destination
// when the newest index covers the roots. Otherwise it copies what the roots
// reach, and publishes an index only when the copy is complete with no hole.
// An error leaves what was proven for the next pass.
func (p *Pass) Run(ctx context.Context, progress func(*account_settings.SpaceBackupProgress)) (*Outcome, error) {
	// Check the pass and identify its recipients.
	ctx = block.WithBackground(ctx)
	if p.Snapshot.GetWorld().GetRootRef().GetRootRef().GetEmpty() || p.Local == nil || p.Source == nil || p.Open == nil || p.Destination == "" {
		return nil, errors.New("backup pass needs a world root, local state, a source and a destination")
	}
	if p.ProviderAccountID == "" || p.EntityID == "" || len(p.Recipients) == 0 {
		return nil, errors.New("backup pass needs the account entity's keys: add a password or key auth method first")
	}
	fingerprint, err := recipientFingerprint(p.ProviderAccountID, p.EntityID, p.Recipients)
	if err != nil {
		return nil, err
	}
	secretsFP, err := SecretsFingerprint(p.Snapshot)
	if err != nil {
		return nil, err
	}

	// Answer up to date when the newest index covers the roots and secrets and
	// was found complete by today's rules.
	local := kvtx_prefixer.NewPrefixer(p.Local, Namespace(p.Destination))
	previous, err := ReadPublished(ctx, local)
	if err != nil {
		return nil, err
	}
	if previous != nil &&
		previous.GetProofStamp() == proofStamp &&
		SameRoots(previous.GetSnapshot(), p.Snapshot) &&
		bytes.Equal(previous.GetRecipientFingerprint(), fingerprint) &&
		bytes.Equal(previous.GetSecretsFingerprint(), secretsFP) {
		return &Outcome{Published: previous, Unchanged: true}, nil
	}

	// Hold the roots for the length of the pass.
	if p.Pin != nil {
		if err := p.Pin(ctx); err != nil {
			return nil, err
		}
	}

	// Open the destination over a generation whose packs it still holds.
	gen, target, objects, release, err := p.openGeneration(ctx, local)
	if err != nil {
		return nil, err
	}
	defer release()

	// Type the roots' blocks through the source's copy view.
	source := p.Source
	if cs, ok := source.(block.CopySource); ok {
		source = cs.GetCopySource()
	}
	heads, roots := SnapshotHeads(p.Snapshot)
	le := p.logger()
	typer, err := packcopy_world.NewWithOptions(ctx, le, source, heads, p.RootTypes, &packcopy_world.Options{ScanUntyped: true})
	if err != nil {
		return nil, err
	}

	// Copy what the roots reach, keeping the first holes.
	incomplete := &account_settings.SpaceBackupIncomplete{}
	result, err := packcopy.Copy(ctx, &packcopy.Options{
		Roots:          roots,
		Target:         target,
		Sources:        []packcopy.Source{source},
		Proofs:         kvtx_prefixer.NewPrefixer(gen, proofsPrefix),
		ProofStamp:     proofStamp,
		Typer:          typer,
		Reads:          4,
		Uploads:        1,
		ReadAheadBytes: backupReadAheadBytes,
		Holes: func(ref *block.BlockRef, reason string) error {
			incomplete.HoleCount++
			if len(incomplete.Holes) < MaxReportedHoles {
				incomplete.Holes = append(incomplete.Holes, &account_settings.SpaceBackupHole{Ref: ref.MarshalString(), Reason: reason})
			}
			return nil
		},
		Progress: func(res packcopy.Result) {
			if progress != nil {
				progress(progressOf(&res))
			}
		},
	})
	counts := progressOf(result)
	if err != nil {
		return &Outcome{Progress: counts}, err
	}

	// Publish nothing when a block is missing.
	if !result.Complete || incomplete.GetHoleCount() != 0 {
		incomplete.Progress = counts
		le.WithField("holes", incomplete.GetHoleCount()).Warn("backup pass incomplete, nothing published")
		return &Outcome{Progress: counts, Incomplete: incomplete}, nil
	}

	// Seal the roots to the entity and write the index.
	sealed, err := Seal(p.Snapshot, p.ProviderAccountID, p.EntityID, p.Recipients)
	if err != nil {
		return &Outcome{Progress: counts}, err
	}
	key := IndexKey(p.Prefix, p.Snapshot.GetWorld().GetSeqno())
	if err := objects.PutObject(ctx, "", key, sealed, "application/octet-stream"); err != nil {
		return &Outcome{Progress: counts}, err
	}

	// Record the index last without persisting plaintext Secret payloads:
	// a stop before this leaves an extra index.
	published := &Published{
		Key:                  strings.TrimPrefix(key, p.Prefix),
		Snapshot:             RedactedSnapshot(p.Snapshot),
		PublishedUnixSeconds: time.Now().Unix(),
		RecipientFingerprint: fingerprint,
		SecretsFingerprint:   secretsFP,
		ProofStamp:           proofStamp,
	}
	if err := writeRow(ctx, local, publishedKey, published); err != nil {
		return &Outcome{Progress: counts}, err
	}
	return &Outcome{Published: published, Progress: counts}, nil
}

// logger returns the pass's logger.
func (p *Pass) logger() *logrus.Entry {
	if p.Log != nil {
		return p.Log
	}
	return logrus.NewEntry(logrus.StandardLogger())
}

// SnapshotHeads returns the World heads a typer reads, the checkpoint first,
// and the roots a copy walks. A retained root uses the World root's
// transform.
func SnapshotHeads(snapshot *Snapshot) ([]*bucket.ObjectRef, []*block.BlockRef) {
	// Start with the checkpoint's World root.
	world := snapshot.GetWorld().GetRootRef()
	heads := []*bucket.ObjectRef{world}
	roots := []*block.BlockRef{world.GetRootRef()}

	// Add each retained root under the World's transform confs.
	for _, ref := range snapshot.GetRetainedRoots() {
		heads = append(heads, &bucket.ObjectRef{
			RootRef:               ref,
			TransformConf:         world.GetTransformConf(),
			TransformConfId:       world.GetTransformConfId(),
			EarlierTransformConfs: world.GetEarlierTransformConfs(),
		})
		roots = append(roots, ref)
	}
	return heads, roots
}

// openGeneration opens the destination over the bound generation's index.
// When that index names a pack the destination lacks, or proofs exist with
// no indexed pack, the rows came from another destination: the pass binds a
// new, empty generation and copies as if nothing were proven.
func (p *Pass) openGeneration(ctx context.Context, local kvtx.Store) (kvtx.Store, *block_store_s3.PackStore, block_store_s3.ObjectStore, func(), error) {
	// Read the binding, starting a generation when there is none.
	binding := &Binding{}
	found, err := readRow(ctx, local, bindingKey, binding)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if !found || binding.GetGeneration() == "" {
		binding = &Binding{Generation: ulid.NewULID()}
		if err := writeRow(ctx, local, bindingKey, binding); err != nil {
			return nil, nil, nil, nil, err
		}
	}

	// Note the generation's indexed packs and whether it holds proofs.
	gen := generationStore(local, binding.GetGeneration())
	packs, proofs, err := readGeneration(ctx, gen)
	if err != nil {
		return nil, nil, nil, nil, err
	}

	// Open the destination and check it holds every indexed pack.
	target, objects, release, err := p.Open(ctx, kvtx_prefixer.NewPrefixer(gen, indexPrefix))
	if err != nil {
		return nil, nil, nil, nil, err
	}
	valid := len(packs) != 0 || !proofs
	if len(packs) != 0 {
		valid, err = p.holdsPacks(ctx, objects, packs)
		if err != nil {
			release()
			return nil, nil, nil, nil, err
		}
	}
	if valid {
		return gen, target, objects, release, nil
	}
	release()

	// Bind a new generation and open the destination over its empty index.
	p.logger().WithFields(logrus.Fields{"generation": binding.GetGeneration(), "packs": len(packs)}).
		Warn("backup proofs name packs the destination lacks, starting a new generation")
	binding = &Binding{Generation: ulid.NewULID()}
	if err := writeRow(ctx, local, bindingKey, binding); err != nil {
		return nil, nil, nil, nil, err
	}
	gen = generationStore(local, binding.GetGeneration())
	target, objects, release, err = p.Open(ctx, kvtx_prefixer.NewPrefixer(gen, indexPrefix))
	if err != nil {
		return nil, nil, nil, nil, err
	}
	return gen, target, objects, release, nil
}

// holdsPacks lists the destination's packs and reports whether it holds
// every pack in ids.
func (p *Pass) holdsPacks(ctx context.Context, objects block_store_s3.ObjectStore, ids map[string]struct{}) (bool, error) {
	// Remove each listed pack from the set.
	missing := maps.Clone(ids)
	dir := p.Prefix + "packs/"
	if err := objects.ListObjects(ctx, "", dir, func(key string, _ int64) error {
		delete(missing, strings.TrimPrefix(key, dir))
		return nil
	}); err != nil {
		return false, err
	}

	// Report whether any remain.
	return len(missing) == 0, nil
}

// generationStore returns the view of a generation's rows.
func generationStore(local kvtx.Store, generation string) kvtx.Store {
	return kvtx_prefixer.NewPrefixer(local, []byte("gen/"+generation+"/"))
}

// readGeneration returns the pack ids a generation's index holds entries of,
// and whether it holds any proof.
func readGeneration(ctx context.Context, gen kvtx.Store) (map[string]struct{}, bool, error) {
	// Open one read transaction on the generation.
	tx, err := gen.NewTransaction(ctx, false)
	if err != nil {
		return nil, false, err
	}
	defer tx.Discard()

	// Collect the ids of the index's pack entries.
	packs := make(map[string]struct{})
	entries := slices.Concat(indexPrefix, indexEntryPrefix)
	if err := tx.ScanPrefixKeys(ctx, entries, func(key []byte) error {
		packs[string(key[len(entries):])] = struct{}{}
		return nil
	}); err != nil {
		return nil, false, err
	}

	// Check for one proof.
	var proofs bool
	err = tx.ScanPrefixKeys(ctx, proofsPrefix, func([]byte) error {
		proofs = true
		return errStopScan
	})
	if err != nil && !errors.Is(err, errStopScan) {
		return nil, false, err
	}
	return packs, proofs, nil
}

// SameRoots reports whether two snapshots name the same World root and
// retained roots, whatever their seqnos.
func SameRoots(a, b *Snapshot) bool {
	return a.GetWorld().GetRootRef().EqualsRef(b.GetWorld().GetRootRef()) &&
		slices.EqualFunc(a.GetRetainedRoots(), b.GetRetainedRoots(), func(x, y *block.BlockRef) bool { return x.EqualsRef(y) })
}

// ReadPublished reads the record of a destination's newest index from its
// namespace, nil when there is none. It makes no call to the destination.
func ReadPublished(ctx context.Context, local kvtx.Store) (*Published, error) {
	// Read the row.
	published := &Published{}
	found, err := readRow(ctx, local, publishedKey, published)
	if err != nil || !found {
		return nil, err
	}
	return published, nil
}

// progressOf converts a copy result to its progress message.
func progressOf(res *packcopy.Result) *account_settings.SpaceBackupProgress {
	if res == nil {
		return &account_settings.SpaceBackupProgress{}
	}
	return &account_settings.SpaceBackupProgress{
		Read:         res.Read,
		ReadBytes:    res.ReadBytes,
		Held:         res.Held,
		Written:      res.Written,
		WrittenBytes: res.WrittenBytes,
		Packs:        res.Packs,
		Proven:       res.Proven,
		Holes:        maps.Clone(res.Holes),
		Complete:     res.Complete,
	}
}

// rowMessage is a message stored in one local row.
type rowMessage interface {
	// MarshalVT encodes the row message.
	MarshalVT() ([]byte, error)
	// UnmarshalVT decodes a row message, replacing its fields.
	UnmarshalVT([]byte) error
}

// readRow decodes one row into msg and reports whether it was found.
func readRow(ctx context.Context, store kvtx.Store, key []byte, msg rowMessage) (bool, error) {
	// Read the row in one short transaction.
	tx, err := store.NewTransaction(ctx, false)
	if err != nil {
		return false, err
	}
	defer tx.Discard()
	data, found, err := tx.Get(ctx, key)
	if err != nil || !found {
		return false, err
	}

	// Decode it.
	return true, msg.UnmarshalVT(data)
}

// writeRow encodes msg into one row and commits it.
func writeRow(ctx context.Context, store kvtx.Store, key []byte, msg rowMessage) error {
	// Encode the message.
	data, err := msg.MarshalVT()
	if err != nil {
		return err
	}

	// Set the row in one short transaction.
	tx, err := store.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer tx.Discard()
	if err := tx.Set(ctx, key, data); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
