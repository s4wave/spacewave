package plugin_list

import (
	"context"
	"errors"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus/inmem"
	"github.com/aperturerobotics/controllerbus/directive"
	directive_controller "github.com/aperturerobotics/controllerbus/directive/controller"
	"github.com/sirupsen/logrus"
)

type recordingResolverHandler struct {
	directive.ResolverHandler
	values []directive.Value
}

func (h *recordingResolverHandler) AddValue(val directive.Value) (uint32, bool) {
	h.values = append(h.values, val)
	return uint32(len(h.values)), true
}

// TestResolveCanceledDoesNotEmitPartialList verifies Resolve returns ctx.Err()
// without publishing a partial AvailablePluginList when the caller cancels.
func TestResolveCanceledDoesNotEmitPartialList(t *testing.T) {
	b := inmem.NewBus(directive_controller.NewController(t.Context(), logrus.NewEntry(logrus.New())))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	r := NewResolver(b, nil, []string{"plugin-a", "plugin-b"}, "", "")
	handler := &recordingResolverHandler{}
	err := r.Resolve(ctx, handler)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if len(handler.values) != 0 {
		t.Fatalf("expected no emitted values on canceled resolve, got %d", len(handler.values))
	}
}
