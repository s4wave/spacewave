package device_flowgraph

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/bus/inmem"
	directive_controller "github.com/aperturerobotics/controllerbus/directive/controller"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	"github.com/sirupsen/logrus"
)

// TestPluginLoaderIgnoresObservers checks that reading what is supplied starts
// no plugin, and that a lookup that demands the type does.
func TestPluginLoaderIgnoresObservers(t *testing.T) {
	// Run a loader that reports the type of each hold.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	b := inmem.NewBus(directive_controller.NewController(ctx, le))
	held := make(chan string, 4)
	release, err := b.AddController(ctx, NewPluginLoader(le, "world", func(ctx context.Context, typeID string) error {
		held <- typeID
		<-ctx.Done()
		return nil
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// Observe one type, which nothing supplies.
	supplied, err := s4wave_flowgraph.ExCheckFlowgraphNodeType(ctx, b, "world", "test/observed")
	if err != nil {
		t.Fatal(err)
	}
	if supplied {
		t.Fatal("a type nothing supplies was reported supplied")
	}

	// Demand another. Its hold is the first the loader starts.
	_, ref, err := b.AddDirective(ctx, s4wave_flowgraph.NewLookupFlowgraphNodeType("world", "test/demanded"), bus.NewCallbackHandler(nil, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer ref.Release()
	select {
	case typeID := <-held:
		if typeID != "test/demanded" {
			t.Fatalf("the loader held %q first", typeID)
		}
	case <-ctx.Done():
		t.Fatal("the loader never held the demanded type")
	}
}
