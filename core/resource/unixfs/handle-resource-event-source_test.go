package resource_unixfs

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	unixfs_sdk "github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	flowgraph_eventsource "github.com/s4wave/spacewave/sdk/flowgraph/eventsource"
)

// openEventSourceClient connects an in-process EventSourceService client to res.
func openEventSourceClient(res *FSHandleResource) flowgraph_eventsource.SRPCEventSourceServiceClient {
	client := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(res.GetMux())))
	return flowgraph_eventsource.NewSRPCEventSourceServiceClient(client)
}

// recvEventBatch reads the next WatchEventsResponse or fails if timeout elapses.
func recvEventBatch(
	t *testing.T,
	strm flowgraph_eventsource.SRPCEventSourceService_WatchEventsClient,
	timeout time.Duration,
) *flowgraph_eventsource.WatchEventsResponse {
	// Wait for the next batch on a goroutine bounded by timeout.
	t.Helper()
	type result struct {
		resp *flowgraph_eventsource.WatchEventsResponse
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		resp, err := strm.Recv()
		ch <- result{resp: resp, err: err}
	}()
	select {
	case res := <-ch:
		if res.err != nil {
			t.Fatalf("WatchEvents recv failed: %v", res.err)
		}
		return res.resp
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for WatchEvents batch after %s", timeout)
		return nil
	}
}

// commitTestFiles writes all relPath -> content entries atomically in one
// BatchFSWriter transaction on res's backing UnixFS World object.
func commitTestFiles(t *testing.T, ctx context.Context, res *FSHandleResource, files map[string]string) {
	// Stage parent directories and files into one BatchFSWriter and commit atomically.
	t.Helper()
	bw := unixfs_world.NewBatchFSWriter(res.ws, res.objKey, res.fsType, "")
	defer bw.Release()
	now := time.Now()
	addedDirs := make(map[string]bool)
	for relPath, content := range files {
		dir, base := path.Split(relPath)
		var parent []string
		if trimmed := strings.Trim(dir, "/"); trimmed != "" {
			parent = strings.Split(trimmed, "/")
			for i := range parent {
				key := strings.Join(parent[:i+1], "/")
				if addedDirs[key] {
					continue
				}
				addedDirs[key] = true
				if err := bw.AddDir(ctx, parent[:i], parent[i], 0o755, now); err != nil {
					t.Fatalf("AddDir %q: %v", key, err)
				}
			}
		}
		if err := bw.AddFile(
			ctx,
			parent,
			base,
			unixfs_sdk.NewFSCursorNodeType_File(),
			int64(len(content)),
			bytes.NewReader([]byte(content)),
			0o644,
			now,
		); err != nil {
			t.Fatalf("AddFile %q: %v", relPath, err)
		}
	}
	if err := bw.Commit(ctx); err != nil {
		t.Fatalf("BatchFSWriter Commit: %v", err)
	}
}

// TestEventSourceFileEditAndFilter verifies that UnixFS EventSourceService
// emits keyed events on matched file edits, ignores unmatched files, and
// resumes cleanly from its stored cursor.
func TestEventSourceFileEditAndFilter(t *testing.T) {
	// Set up an object-backed UnixFS handle and EventSource client.
	ctx, _, _, res, cleanup := setupFSHandleResourceClient(t)
	defer cleanup()
	esClient := openEventSourceClient(res)

	// Open a glob-filtered WatchEvents stream for **/*.org files.
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	strm, err := esClient.WatchEvents(watchCtx, &flowgraph_eventsource.WatchEventsRequest{
		Parameters: map[string]string{EventSourceGlobParameter: "**/*.org"},
	})
	if err != nil {
		t.Fatalf("WatchEvents: %v", err)
	}

	// Commit an unmatched file and a matched .org file; expect only doc.org.
	commitTestFiles(t, ctx, res, map[string]string{
		"README.md": "ignored",
		"doc.org":   "* v1\nhello",
	})
	batch1 := recvEventBatch(t, strm, 5*time.Second)
	if len(batch1.GetEvents()) != 1 || batch1.GetEvents()[0].GetKey() != "doc.org" {
		t.Fatalf("batch1 events = %v, want single key doc.org", batch1.GetEvents())
	}

	// Edit the unmatched file and then edit doc.org in place; expect a new EventId for doc.org.
	commitTestFiles(t, ctx, res, map[string]string{"README.md": "still ignored"})
	commitTestFiles(t, ctx, res, map[string]string{"doc.org": "* v2\nupdated"})
	batch2 := recvEventBatch(t, strm, 5*time.Second)
	if len(batch2.GetEvents()) != 1 || batch2.GetEvents()[0].GetKey() != "doc.org" {
		t.Fatalf("batch2 events = %v, want single key doc.org", batch2.GetEvents())
	}
	if batch2.GetEvents()[0].GetEventId() == batch1.GetEvents()[0].GetEventId() {
		t.Fatalf("expected new EventId after in-place content edit, got %q", batch2.GetEvents()[0].GetEventId())
	}

	// Close the first stream and resume from batch2's cursor; only a new nested edit should arrive.
	cancel()
	resumeCtx, cancelResume := context.WithCancel(ctx)
	defer cancelResume()
	strm2, err := esClient.WatchEvents(resumeCtx, &flowgraph_eventsource.WatchEventsRequest{
		Cursor:     batch2.GetNextCursor(),
		Parameters: map[string]string{EventSourceGlobParameter: "**/*.org"},
	})
	if err != nil {
		t.Fatalf("WatchEvents resume: %v", err)
	}
	commitTestFiles(t, ctx, res, map[string]string{"notes/plan.org": "* nested"})
	batch3 := recvEventBatch(t, strm2, 5*time.Second)
	if len(batch3.GetEvents()) != 1 || batch3.GetEvents()[0].GetKey() != "notes/plan.org" {
		t.Fatalf("batch3 events = %v, want single key notes/plan.org", batch3.GetEvents())
	}
}

// TestEventSourceExcludePreventsLoop verifies that excluded output files never
// trigger events in in-place watch configurations.
func TestEventSourceExcludePreventsLoop(t *testing.T) {
	// Set up an object-backed UnixFS handle and EventSource client.
	ctx, _, _, res, cleanup := setupFSHandleResourceClient(t)
	defer cleanup()
	esClient := openEventSourceClient(res)

	// Watch top-level files except generated summary.md and index.html.
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	strm, err := esClient.WatchEvents(watchCtx, &flowgraph_eventsource.WatchEventsRequest{
		Parameters: map[string]string{
			EventSourceGlobParameter:    "*",
			EventSourceExcludeParameter: "summary.md,index.html",
		},
	})
	if err != nil {
		t.Fatalf("WatchEvents: %v", err)
	}

	// Commit excluded outputs first, then the source document; only doc.org should fire.
	commitTestFiles(t, ctx, res, map[string]string{
		"summary.md": "- bullet",
		"index.html": "<html></html>",
	})
	commitTestFiles(t, ctx, res, map[string]string{"doc.org": "* source"})
	batch := recvEventBatch(t, strm, 5*time.Second)
	if len(batch.GetEvents()) != 1 || batch.GetEvents()[0].GetKey() != "doc.org" {
		t.Fatalf("batch events = %v, want single key doc.org", batch.GetEvents())
	}
}

// TestEventSourceSubtreePruning500Files verifies that editing one file in a
// 500-file UnixFS tree rescans only the directories along the changed path.
func TestEventSourceSubtreePruning500Files(t *testing.T) {
	// Populate 50 directories with 10 files each (500 files total) in one batch.
	ctx, _, _, res, cleanup := setupFSHandleResourceClient(t)
	defer cleanup()
	files := make(map[string]string, 500)
	for d := range 50 {
		for f := range 10 {
			files[fmt.Sprintf("dir-%02d/file-%d.org", d, f)] = fmt.Sprintf("v1-%d-%d", d, f)
		}
	}
	commitTestFiles(t, ctx, res, files)

	// Run the initial full scan on a fresh handle at the committed revision.
	filter := newEventPathFilter(map[string]string{EventSourceGlobParameter: "**/*.org"})
	h1, _, err := res.newWatchHandle(ctx)
	if err != nil {
		t.Fatalf("newWatchHandle 1: %v", err)
	}
	defer h1.Release()
	scan1, listed1, err := scanEventDir(ctx, h1, nil, "", filter)
	if err != nil {
		t.Fatalf("initial scanEventDir: %v", err)
	}
	if listed1 < 51 {
		t.Fatalf("initial listedDirs = %d, want >= 51", listed1)
	}
	files1 := make(map[string]string)
	scan1.collect("", files1)
	if len(files1) != 500 {
		t.Fatalf("initial matched files = %d, want 500", len(files1))
	}

	// Edit one file in dir-00 and rescan; only root and dir-00 (2 dirs) should be listed.
	commitTestFiles(t, ctx, res, map[string]string{"dir-00/file-0.org": "v2-updated"})
	h2, _, err := res.newWatchHandle(ctx)
	if err != nil {
		t.Fatalf("newWatchHandle 2: %v", err)
	}
	defer h2.Release()
	scan2, listed2, err := scanEventDir(ctx, h2, scan1, "", filter)
	if err != nil {
		t.Fatalf("incremental scanEventDir: %v", err)
	}
	if listed2 > 2 {
		t.Fatalf("incremental listedDirs = %d, want <= 2 (root + dir-00)", listed2)
	}
	files2 := make(map[string]string)
	scan2.collect("", files2)
	events := diffEventFiles(files1, files2)
	if len(events) != 1 || events[0].GetKey() != "dir-00/file-0.org" {
		t.Fatalf("diff events = %v, want single key dir-00/file-0.org", events)
	}
}
