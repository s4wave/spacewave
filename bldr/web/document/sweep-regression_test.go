package web_document

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/bldr/util/cstate"
	web_view "github.com/s4wave/spacewave/bldr/web/view"
	"github.com/sirupsen/logrus"
)

type noopDocHandler struct{}

func (noopDocHandler) HandleWebView(context.Context, web_view.WebView) {}

func TestWebViewOpenStreamDoesNotHoldCStateLockDuringOpen(t *testing.T) {
	t.Parallel()

	// OpenStreamFunc calls r.GetWebViews which acquires cstate.mtx; if WebViewOpenStream
	// held cstate.mtx across OpenRpcStream this would deadlock.
	log := logrus.New()
	log.SetLevel(logrus.ErrorLevel)
	le := logrus.NewEntry(log)
	b, _, err := core.NewCoreBus(t.Context(), le)
	if err != nil {
		t.Fatalf("NewCoreBus: %v", err)
	}
	defer b.Close()

	var remote *Remote
	var reentrantErr error
	openStream := func(ctx context.Context, _ srpc.PacketDataHandler, _ srpc.CloseHandler) (srpc.PacketWriter, error) {
		// Re-entering cstate while OpenRpcStream runs proves cstate.mtx is not held.
		checkCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		defer cancel()
		_, reentrantErr = remote.GetWebViews(checkCtx)
		return nil, context.Canceled
	}
	remote, err = NewRemote(t.Context(), le, b, noopDocHandler{}, "doc-1", openStream)
	if err != nil {
		t.Fatalf("NewRemote: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	execDone := make(chan error, 1)
	go func() { execDone <- remote.cstate.Execute(ctx, nil) }()

	// Seed readiness with one view so WebViewOpenStream proceeds to OpenRpcStream.
	_, err = remote.cstate.Apply(ctx, func(ctx context.Context, _ *cstate.CStateWriter[*Remote]) (bool, error) {
		return remote.handleWebStatus(ctx, &WebDocumentStatus{
			Snapshot: true,
			WebViews: []*WebViewStatus{{Id: "view-1"}},
		})
	})
	if err != nil {
		cancel()
		<-execDone
		t.Fatalf("Apply: %v", err)
	}

	callCtx, callCancel := context.WithTimeout(ctx, time.Second)
	defer callCancel()
	_, _ = remote.WebViewOpenStream(callCtx, nil, nil, "view-1")
	cancel()
	<-execDone
	if reentrantErr != nil {
		t.Fatalf("GetWebViews deadlocked inside WebViewOpenStream (cstate lock held across RPC): %v", reentrantErr)
	}
}
