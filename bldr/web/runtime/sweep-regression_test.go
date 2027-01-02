package web_runtime

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/bldr/util/cstate"
	web_document "github.com/s4wave/spacewave/bldr/web/document"
	fetch "github.com/s4wave/spacewave/bldr/web/fetch"
	"github.com/sirupsen/logrus"
)

type noopRuntimeHandler struct{}

func (noopRuntimeHandler) HandleWebDocument(web_document.WebDocument)           {}
func (noopRuntimeHandler) HandleFetch(fetch.SRPCFetchService_FetchStream) error { return nil }

func TestHandleWebDocumentStatusesEmptySnapshotWakesWaitReady(t *testing.T) {
	t.Parallel()

	// Construct a Remote backed by an in-memory bus and run its cstate loop.
	log := logrus.New()
	log.SetLevel(logrus.ErrorLevel)
	le := logrus.NewEntry(log)
	b, _, err := core.NewCoreBus(t.Context(), le)
	if err != nil {
		t.Fatalf("NewCoreBus: %v", err)
	}
	defer b.Close()

	remote, err := NewRemote(le, b, noopRuntimeHandler{}, "runtime-1", srpc.NewClient(nil), nil)
	if err != nil {
		t.Fatalf("NewRemote: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	execDone := make(chan error, 1)
	go func() { execDone <- remote.cstate.Execute(ctx, nil) }()

	// Register a watcher before delivering the empty initial snapshot so the
	// transition from !ready -> ready must mark dirty=true and wake watchers.
	woke := make(chan struct{}, 1)
	rel, err := remote.cstate.AddWatcher(ctx, false, func(_ context.Context, val *Remote) {
		if val.ready {
			select {
			case woke <- struct{}{}:
			default:
			}
		}
	})
	if err != nil {
		cancel()
		<-execDone
		t.Fatalf("AddWatcher: %v", err)
	}
	defer rel()

	// Deliver an empty initial snapshot; handleWebRuntimeStatus must report dirty=true.
	dirty, err := remote.cstate.Apply(ctx, func(ctx context.Context, _ *cstate.CStateWriter[*Remote]) (bool, error) {
		return remote.handleWebRuntimeStatus(ctx, &WebRuntimeStatus{Snapshot: true})
	})
	if err != nil {
		cancel()
		<-execDone
		t.Fatalf("Apply empty snapshot: %v", err)
	}
	if !dirty {
		cancel()
		<-execDone
		t.Fatal("empty initial snapshot returned dirty=false; WaitReady watchers would hang")
	}

	select {
	case <-woke:
	case <-time.After(time.Second):
		cancel()
		<-execDone
		t.Fatal("watcher did not wake on empty initial snapshot")
	}
	cancel()
	<-execDone
}
