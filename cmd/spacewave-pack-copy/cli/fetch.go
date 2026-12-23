//go:build !js && !wasip1

package packcopy_cli

import (
	"context"
	"maps"
	"os"
	"os/signal"
	"syscall"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/packcopy"
	kvtx_prefixer "github.com/s4wave/spacewave/db/kvtx/prefixer"
	"github.com/sirupsen/logrus"
)

// runFetch runs one fetch pass over the copy's roots, so the copy that follows
// finds its blocks in the measure cache. It opens the target as the copy does
// and writes nothing to it.
func (a *Args) runFetch(*cli.Context) error {
	// Stop on a signal. The blocks already read stay in the cache.
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	r, err := a.open(ctx)
	if err != nil {
		return err
	}
	defer r.close()

	// Open the sources, of which the cache must take writes.
	roots, heads, err := a.openRoots(ctx)
	if err != nil {
		return err
	}
	opened, err := a.openSources(ctx, r)
	if err != nil {
		return err
	}
	defer opened.close()
	if !opened.measureCache.Writable() {
		return errors.New("fetch needs a writable --measure-cache")
	}
	typer, closeTyper, err := a.openTyper(ctx, r, opened, heads)
	if err != nil {
		return err
	}

	// Run the pass, saving the byte count with each batch.
	undecoded := undecodedLog{le: r.le}
	var dropped int
	opts := &packcopy.FetchOptions{
		Roots:   roots,
		Sources: opened.sources,
		Placer:  r.source,
		Cache:   opened.measureCache,
		Queue:   kvtx_prefixer.NewPrefixer(r.scratch, fetchPrefix),
		Proofs:  kvtx_prefixer.NewPrefixer(r.scratch, proofsPrefix),
		Stranded: func(ref packcopy.HeldRef) {
			r.le.WithFields(logrus.Fields{
				"block":  ref.Block.MarshalString(),
				"target": ref.Target.MarshalString(),
			}).Warn("a held-only ref names a block this store holds, and no other ref reaches it")
		},
		Dropped: func(ref *block.BlockRef, reason string) {
			if dropped++; dropped <= maxDroppedLogged {
				r.le.WithFields(logrus.Fields{"block": ref.MarshalString(), "reason": reason}).Warn("no source serves a block")
			}
		},
		Undecoded: undecoded.log,
		Progress: func(p packcopy.FetchResult) {
			if werr := writeUsed(r.scratch, r.meter.Used()); werr != nil {
				r.le.WithError(werr).Warn("save source byte count")
			}
			r.le.WithFields(r.fetchFields(&p, opened)).Info("batch fetched")
		},
	}
	if typer != nil {
		defer closeTyper()
		opts.Typer, opts.Holder = typer, typer
	}
	result, err := packcopy.Fetch(ctx, opts)
	if result != nil {
		r.le.WithFields(r.fetchFields(result, opened)).WithFields(logrus.Fields{
			"complete":    err == nil,
			"untyped":     result.Untyped,
			"undecodable": result.Undecodable,
		}).Info("fetch finished")
	}
	if err == nil && result.Stranded != 0 {
		err = errors.Errorf("%d held-only refs name blocks this store holds, and the copy would leave them behind", result.Stranded)
	}
	return err
}

// fetchFields describes a fetch result with the source counters.
func (r *run) fetchFields(p *packcopy.FetchResult, opened *openedSources) logrus.Fields {
	fields := logrus.Fields{
		"local":     p.Local,
		"fetched":   p.Fetched,
		"queued":    p.Queued,
		"stranded":  p.Stranded,
		"short":     p.Short,
		"restarted": p.Restarted,
		"used":      r.meter.Used(),
	}
	for reason, count := range p.Dropped {
		fields["dropped-"+reason] = count
	}
	maps.Copy(fields, opened.stats())
	return fields
}

// maxDroppedLogged bounds the blocks no source served that one pass logs. The
// copy that follows lists them all as holes.
const maxDroppedLogged = 100

// maxUndecodedLogged bounds the undecoded blocks one pass logs.
const maxUndecodedLogged = 100

// undecodedLog logs the first blocks a pass read by their recorded refs alone.
type undecodedLog struct {
	// le logs them.
	le *logrus.Entry
	// logged counts them.
	logged int
}

// log logs one block.
func (l *undecodedLog) log(b packcopy.UndecodedBlock) {
	if l.logged++; l.logged <= maxUndecodedLogged {
		l.le.WithFields(logrus.Fields{"block": b.Ref.MarshalString(), "typed": b.Typed, "leaf": b.Leaf}).Info("only recorded refs lead below this block")
	}
}
