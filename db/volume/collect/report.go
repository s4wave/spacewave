package volume_collect

import (
	"slices"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
)

// gcReportInterval is the longest a run of back-to-back passes goes
// unreported.
const gcReportInterval = time.Minute

// passReport sums the collection passes since the last report. A collector
// with work left runs its passes back to back, about one a second for as long
// as an adoption or a sweep lasts, so the loop reports the sum of a run instead
// of each pass.
type passReport struct {
	// sum holds the summed counters of the passes, and the flags any of them
	// set.
	sum block_gc.CollectResult
	// passes counts the passes summed.
	passes uint64
	// since is when the first summed pass ended.
	since time.Time
	// proof sums the front proofs run between the passes.
	proof block_gc.FrontProof
}

// addProof sums proof, a front proof run after a pass, into the report.
func (r *passReport) addProof(proof *block_gc.FrontProof) {
	r.proof.Add(proof)
}

// add sums res, a pass that ended at now, into the report.
func (r *passReport) add(res *block_gc.CollectResult, now time.Time) {
	// Start the period at the first pass.
	if r.passes == 0 {
		r.since = now
	}
	r.passes++
	s := &r.sum

	// Sum the counters every pass moves.
	s.Netted += res.Netted
	s.Counted += res.Counted
	s.Queued += res.Queued
	s.Freed += res.Freed
	s.Kept += res.Kept
	s.Leaked += res.Leaked
	s.Lapsed += res.Lapsed
	s.Duration += res.Duration

	// Sum the settle's counters.
	s.Unmarked += res.Unmarked
	s.Seeded += res.Seeded
	s.FrontScanned += res.FrontScanned
	s.RefScanned += res.RefScanned
	s.Popped += res.Popped
	s.ForeignConverted += res.ForeignConverted
	s.Parked += res.Parked
	s.Swept += res.Swept

	// Keep each transition, the last whole front scan, and whether work is
	// left.
	s.Flipped = s.Flipped || res.Flipped
	s.Settled = s.Settled || res.Settled
	if res.FrontDone {
		s.FrontDone, s.Front = true, res.Front
	}
	s.More = res.More
}

// due reports whether the summed passes are reported now: at a flip or a
// settle, when the run ends with no work left, and once an interval while it
// lasts.
func (r *passReport) due(now time.Time) bool {
	if r.passes == 0 {
		return false
	}
	return r.sum.Flipped || r.sum.Settled || !r.sum.More || now.Sub(r.since) >= gcReportInterval
}

// settling reports whether a summed pass moved the settle.
func (r *passReport) settling() bool {
	s := &r.sum
	return s.FrontScanned != 0 || s.RefScanned != 0 || s.Unmarked != 0 || s.Seeded != 0 || s.Popped != 0 ||
		s.ForeignConverted != 0 || s.Parked != 0 || s.Swept != 0 || s.Flipped || s.Settled ||
		r.proof.Read != 0 || r.proof.Absent != 0
}

// log writes the summed passes that changed anything, at Info only when one
// moved the settle, and empties the report.
func (r *passReport) log(le *logrus.Entry) {
	// Take the sum and empty the report, then skip passes that changed
	// nothing.
	s, proof := r.sum, r.proof
	settling, passes := r.settling(), r.passes
	*r = passReport{}
	if s.Netted == 0 && s.Freed == 0 && s.Lapsed == 0 && !settling {
		return
	}

	// Report the counters every pass moves.
	le = le.
		WithField("passes", passes).
		WithField("netted", s.Netted).
		WithField("counted", s.Counted).
		WithField("queued", s.Queued).
		WithField("freed", s.Freed).
		WithField("kept", s.Kept).
		WithField("leaked", s.Leaked).
		WithField("lapsed", s.Lapsed).
		WithField("more", s.More).
		WithField("duration", s.Duration.String())
	if !settling {
		le.Debug("gc passes completed")
		return
	}

	// Add the settle's counters.
	le = le.
		WithField("unmarked", s.Unmarked).
		WithField("seeded", s.Seeded).
		WithField("front-scanned", s.FrontScanned).
		WithField("popped", s.Popped).
		WithField("parked", s.Parked).
		WithField("swept", s.Swept).
		WithField("flipped", s.Flipped).
		WithField("settled", s.Settled)
	if s.RefScanned != 0 {
		le = le.WithField("ref-scanned", s.RefScanned)
	}
	if s.ForeignConverted != 0 {
		le = le.WithField("foreign-converted", s.ForeignConverted)
	}
	if s.FrontDone {
		le = le.WithField("front", s.Front)
	}
	if proof.Read != 0 || proof.Absent != 0 {
		le = le.
			WithField("front-proof-read", proof.Read).
			WithField("front-proof-absent", proof.Absent).
			WithField("front-proved", proof.Proved).
			WithField("front-unproved", proof.Unproved).
			WithField("front-proof-rewritten", proof.Rebuild.Rewritten).
			WithField("front-proof-dropped", proof.Rebuild.Dropped)
	}
	le.Info("gc passes completed")
}

// gcHoldReportInterval is the longest a flip held for one reason goes
// unreported.
const gcHoldReportInterval = time.Hour

// holdReport tracks what holds an Open generation's flip across passes, so a
// Volume that cannot settle says why at Info instead of passing in silence.
// It reports when the hold changes and once an interval while it lasts. A
// flip ends the hold, and a pass that did not try the flip leaves it as it
// was.
type holdReport struct {
	// hold is the last hold a pass that tried the flip reported.
	hold block_gc.FlipHold
	// since is when that hold began.
	since time.Time
	// logged is when the hold was last reported.
	logged time.Time
}

// note takes the hold of res, a pass that ended at now, and reports whether
// it is due in the log.
func (h *holdReport) note(res *block_gc.CollectResult, now time.Time) bool {
	// A flip ends the hold; a pass that did not try the flip keeps it.
	if res.Flipped {
		*h = holdReport{}
		return false
	}
	if res.FlipHold == block_gc.FlipHoldNone {
		return false
	}

	// Report a new hold at once, and the same hold once an interval.
	if res.FlipHold != h.hold {
		h.hold, h.since, h.logged = res.FlipHold, now, now
		return true
	}
	if now.Sub(h.logged) < gcHoldReportInterval {
		return false
	}
	h.logged = now
	return true
}

// log writes the hold and how long it has lasted.
func (h *holdReport) log(le *logrus.Entry, now time.Time) {
	le.WithField("held-by", h.hold.String()).
		WithField("held-for", now.Sub(h.since).Round(time.Second).String()).
		Info("gc flip held")
}

// absentReport names the front entries whose blocks the Volume does not store.
// Such an entry holds the flip until its block arrives or its holder lets go,
// so nothing is freed meanwhile, and only its name leads to the writer.
type absentReport struct {
	// sample is what the last report named.
	sample []*block.BlockRef
	// logged is when that was.
	logged time.Time
}

// note takes what a whole pass over the front that ended at now found missing,
// or nil when no pass ended, and reports whether it is due in the log: when the
// named blocks changed, and once an interval while they stay.
func (a *absentReport) note(missing *block_gc.FrontMissing, now time.Time) bool {
	// Wait for a pass to end, and forget the blocks once a pass finds none.
	if missing == nil {
		return false
	}
	if missing.Count == 0 {
		*a = absentReport{}
		return false
	}

	// Skip blocks the last report named, until an interval passed.
	if slices.EqualFunc(a.sample, missing.Sample, block_gc.SameRef) && now.Sub(a.logged) < gcHoldReportInterval {
		return false
	}
	a.sample, a.logged = missing.Sample, now
	return true
}

// log writes the blocks the last note took.
func (a *absentReport) log(le *logrus.Entry, missing *block_gc.FrontMissing) {
	names := make([]string, len(missing.Sample))
	for i, ref := range missing.Sample {
		names[i] = ref.MarshalString()
	}
	le.WithField("absent", missing.Count).
		WithField("blocks", names).
		Warn("gc front holds blocks this volume does not store")
}

// gcStallReportInterval is how long the collector works without a flip, a
// settle or a named hold before each report of it.
const gcStallReportInterval = 5 * time.Minute

// stallReport tracks passes that do work but neither flip, settle nor name a
// hold. A pass that ends with netting or freeing left never tries the flip, so
// holdReport stays silent while nothing is freed. A Settled generation has
// nothing to flip, so there only passes that leave work count.
type stallReport struct {
	// since is when the last flip, settle, named hold or Settled pass without
	// work left was, or the first pass.
	since time.Time
	// logged is when the stall was last reported, or since.
	logged time.Time
	// worked reports that a pass since logged netted a page or left work.
	worked bool
}

// note takes res, a pass that ended at now, and reports whether the stall is
// due in the log. A Volume with no work never reports.
func (r *stallReport) note(res *block_gc.CollectResult, now time.Time) bool {
	// Progress, a hold that holdReport names, or a Settled generation the pass
	// left no work in starts the wait over.
	idle := res.Generation == block_gc.Generation_GENERATION_SETTLED && !res.More
	if r.since.IsZero() || res.Flipped || res.Settled || idle || res.FlipHold != block_gc.FlipHoldNone {
		*r = stallReport{since: now, logged: now}
		return false
	}

	// Report once an interval, only if a pass in it had work.
	r.worked = r.worked || res.More || res.Netted != 0
	if now.Sub(r.logged) < gcStallReportInterval {
		return false
	}
	worked := r.worked
	r.logged, r.worked = now, false
	return worked
}

// log writes how long the stall has lasted and what res, its last pass, left.
func (r *stallReport) log(le *logrus.Entry, res *block_gc.CollectResult, now time.Time) {
	le.WithField("stalled-for", now.Sub(r.since).Round(time.Second).String()).
		WithField("more", res.More).
		WithField("generation", res.Generation.String()).
		WithField("up-pages", res.UpPages).
		WithField("down-pages", res.DownPages).
		Info("gc working without a flip")
}
