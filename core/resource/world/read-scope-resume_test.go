//go:build !js

package resource_world_test

import (
	"context"
	"slices"
	"testing"
	"time"

	device_policy "github.com/s4wave/spacewave/core/device/policy"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/sirupsen/logrus"
)

// scopedReport is one change a scoped watch reported.
type scopedReport struct {
	seqno   uint64
	unknown bool
	keys    []string
	// named holds the keys and the subjects of the reported links.
	named []string
}

// newScopedReport copies one reported change.
func newScopedReport(seqno uint64, changes *world.ChangeSet) scopedReport {
	named := slices.Clone(changes.Keys)
	for _, q := range changes.Quads {
		if key, err := world.GraphValueToKey(q.GetSubject()); err == nil {
			named = append(named, key)
		}
	}
	slices.Sort(named)
	return scopedReport{
		seqno: seqno, unknown: changes.Unknown,
		keys:  slices.Sorted(slices.Values(changes.Keys)),
		named: slices.Compact(named),
	}
}

// watchScoped watches the notes of a World after seqno. Each report waits for
// the test to take it, so commits can land while the watch reports one.
func watchScoped(t *testing.T, engine world.Engine, seqno uint64) <-chan scopedReport {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	scoped := resource_world.NewReadScopedEngine(ctx, engine, []*device_policy.WorldReadScope{{TypeId: "test/note"}})
	reports, done := make(chan scopedReport), make(chan struct{})
	go func() {
		defer close(done)
		_ = world.WatchChanges(ctx, scoped, seqno, func(seqno uint64, changes *world.ChangeSet) error {
			select {
			case reports <- newScopedReport(seqno, changes):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	t.Cleanup(func() { cancel(); <-done })
	return reports
}

// nextScoped waits for the next report.
func nextScoped(t *testing.T, reports <-chan scopedReport) scopedReport {
	t.Helper()
	select {
	case got := <-reports:
		return got
	case <-time.After(10 * time.Second):
		t.Fatal("no report")
		return scopedReport{}
	}
}

// newReplaceableWorld returns an Engine whose World SetRootRef can replace.
func newReplaceableWorld(t *testing.T) *world_block.Engine {
	t.Helper()
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(log)
	cursor := bucket_lookup.NewCursor(t.Context(), nil, le, nil, block_mock.NewMockStore(0), nil, nil, nil, nil)
	engine, err := world_block.NewEngine(t.Context(), le, cursor, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	return engine
}

// TestReadScopedWatchKeepsCommitsWhileReindexing commits to an object the scope
// just admitted, then to an older one, while the watch still reports the
// admission. The first commit must be reported although the watch did not yet
// follow the new object when the commit landed.
func TestReadScopedWatchKeepsCommitsWhileReindexing(t *testing.T) {
	// Admit a second note.
	ctx := t.Context()
	engine := newReplaceableWorld(t)
	reports := watchScoped(t, engine, seedTypedObject(ctx, t, engine, "note/old", "test/note", []byte("old")))
	time.Sleep(100 * time.Millisecond)
	seedTypedObject(ctx, t, engine, "note/new", "test/note", []byte("new"))
	time.Sleep(100 * time.Millisecond)

	// Commit to both while the watch hands the admission over.
	changed := seedTypedObject(ctx, t, engine, "note/new", "", []byte("new again"))
	last := seedTypedObject(ctx, t, engine, "note/old", "", []byte("old again"))
	time.Sleep(100 * time.Millisecond)

	// Expect the commit to the new note among the reports after its admission.
	var got []scopedReport
	for len(got) == 0 || got[len(got)-1].seqno < last {
		got = append(got, nextScoped(t, reports))
	}
	if !slices.ContainsFunc(got, func(r scopedReport) bool {
		return r.seqno >= changed && (r.unknown || slices.Contains(r.keys, "note/new"))
	}) {
		t.Fatalf("reports %+v miss the change of note/new at %d", got, changed)
	}
}

// TestReadScopedWatchKeepsNewOnlyCommitWhileReindexing commits only to the
// newly admitted note while its admission report is held, proving the reindex
// restart does not skip ahead past that commit using the old interest cursor.
func TestReadScopedWatchKeepsNewOnlyCommitWhileReindexing(t *testing.T) {
	// Admit a second note while leaving the admission report unread so cb blocks.
	ctx := t.Context()
	engine := newReplaceableWorld(t)
	reports := watchScoped(t, engine, seedTypedObject(ctx, t, engine, "note/old", "test/note", []byte("old")))
	time.Sleep(100 * time.Millisecond)
	admittedSeq := seedTypedObject(ctx, t, engine, "note/new", "test/note", []byte("new"))
	time.Sleep(100 * time.Millisecond)

	// Commit only to note/new while the admission report is still blocked.
	changed := seedTypedObject(ctx, t, engine, "note/new", "", []byte("new again"))
	time.Sleep(100 * time.Millisecond)

	// Drain the admission report and verify the follow-up commit to note/new arrives.
	var got []scopedReport
	for len(got) == 0 || got[len(got)-1].seqno < admittedSeq {
		got = append(got, nextScoped(t, reports))
	}
	next := nextScoped(t, reports)
	if next.seqno < changed || (!next.unknown && !slices.Contains(next.keys, "note/new")) {
		t.Fatalf("got follow-up %+v, want change of note/new at %d", next, changed)
	}
}

// TestReadScopedWatchReplacedWorld replaces the World below the seqno a scoped
// watch reached, while it runs and before it resumes. Both must be told to read
// again, then receive the next commit though its seqno repeats.
func TestReadScopedWatchReplacedWorld(t *testing.T) {
	for _, resumed := range []bool{false, true} {
		t.Run(map[bool]string{false: "running", true: "resumed"}[resumed], func(t *testing.T) {
			// Reach a World with two notes.
			ctx := t.Context()
			engine := newReplaceableWorld(t)
			seqno := seedTypedObject(ctx, t, engine, "note/a", "test/note", nil)
			before := engine.GetRootRef()
			ahead := seedTypedObject(ctx, t, engine, "note/b", "test/note", nil)
			var reports <-chan scopedReport
			if !resumed {
				reports = watchScoped(t, engine, ahead)
				time.Sleep(100 * time.Millisecond)
			}

			// Go back to the World before the second.
			if err := engine.SetRootRef(ctx, before); err != nil {
				t.Fatal(err)
			}
			if resumed {
				reports = watchScoped(t, engine, ahead)
			}
			if got := nextScoped(t, reports); !got.unknown || got.seqno != seqno {
				t.Fatalf("report = %+v, want unknown at %d", got, seqno)
			}

			// Commit again.
			want := seedTypedObject(ctx, t, engine, "note/a", "", []byte("again"))
			if want > ahead {
				t.Fatalf("the commit reached %d, want at most %d", want, ahead)
			}
			if got := nextScoped(t, reports); got.seqno != want || !slices.Equal(got.keys, []string{"note/a"}) {
				t.Fatalf("report = %+v, want note/a at %d", got, want)
			}
		})
	}
}

// TestReadScopedWatchResumesPastRemovedObject resumes a scoped watch after
// objects left its scope while it was away. The watch must name each one, as a
// watch that kept running does, and nothing that never was in scope.
func TestReadScopedWatchResumesPastRemovedObject(t *testing.T) {
	// Create objects inside and outside the scope.
	ctx := t.Context()
	engine := newReplaceableWorld(t)
	for _, key := range []string{"note/deleted", "note/kept", "note/retyped"} {
		seedTypedObject(ctx, t, engine, key, "test/note", []byte("body"))
	}
	seqno := seedTypedObject(ctx, t, engine, "secret/a", "test/secret", []byte("body"))
	running := watchScoped(t, engine, seqno)
	time.Sleep(100 * time.Millisecond)

	// Take two of them out of the scope in one commit.
	if err := world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		if err := world_types.SetObjectType(ctx, ws, "note/retyped", "test/secret"); err != nil {
			return err
		}
		if err := world_types.SetObjectType(ctx, ws, "secret/a", "test/other"); err != nil {
			return err
		}
		_, err := ws.DeleteObject(ctx, "note/deleted")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Expect the running and the resumed watch to report the same.
	want := []string{"note/deleted", "note/retyped"}
	for name, reports := range map[string]<-chan scopedReport{"running": running, "resumed": watchScoped(t, engine, seqno)} {
		t.Run(name, func(t *testing.T) {
			if got := nextScoped(t, reports); got.unknown || !slices.Equal(got.named, want) {
				t.Fatalf("reported %+v, want %v", got, want)
			}
		})
	}
}
