package stream_srpc

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// cancelHandler cancels a caller when it first asks for a link.
type cancelHandler struct {
	// cancel cancels the caller.
	cancel context.CancelFunc
	// lookups is the number of links asked for.
	lookups atomic.Int32
}

// HandleDirective counts link requests and resolves none.
func (h *cancelHandler) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	if _, ok := di.GetDirective().(link.EstablishLinkWithPeer); ok {
		h.lookups.Add(1)
		h.cancel()
	}
	return nil, nil
}

// TestMultiOpenStopsWhenCanceled checks that a canceled caller does not make
// the function ask for links to the remaining peers.
func TestMultiOpenStopsWhenCanceled(t *testing.T) {
	// Cancel the caller during the attempt on the first peer.
	le := logrus.NewEntry(logrus.New())
	b, _, err := core.NewCoreBus(t.Context(), le)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	h := &cancelHandler{cancel: cancel}
	rel, err := b.AddHandler(h)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	// Try three peers.
	open := NewMultiOpenStreamFunc(b, le, "test", "", []peer.ID{"a", "b", "c"}, 0, 0)
	if _, err := open(ctx, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("open: %v, want context.Canceled", err)
	}
	if n := h.lookups.Load(); n != 1 {
		t.Fatalf("a canceled caller asked for links to %d peers, want 1", n)
	}
}
