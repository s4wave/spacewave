package link_holdopen_controller

import (
	"context"
	"strconv"
	"testing"

	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/net/link"
	"github.com/sirupsen/logrus"
)

// cleanupInstance is a directive instance that remembers its handler.
type cleanupInstance struct {
	directive.Instance

	// handler is the handler of the last reference.
	handler directive.ReferenceHandler
	// disposeOnAdd disposes the directive before AddReference returns.
	disposeOnAdd bool
}

// AddReference records cb and returns a reference.
func (i *cleanupInstance) AddReference(_ context.Context, cb directive.ReferenceHandler, _ bool) directive.Reference {
	i.handler = cb
	if i.disposeOnAdd {
		cb.HandleInstanceDisposed(i)
	}
	return &cleanupReference{i: i}
}

// cleanupReference is a reference to a cleanupInstance.
type cleanupReference struct {
	// i is the referenced instance.
	i *cleanupInstance
}

// Release does nothing.
func (*cleanupReference) Release() {}

// TestDisposedDirectiveIsNotRetained checks that a directive disposed while the
// controller adds its reference leaves nothing behind.
func TestDisposedDirectiveIsNotRetained(t *testing.T) {
	c, err := NewController(nil, logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}
	c.handleEstablishLink(t.Context(), &cleanupInstance{disposeOnAdd: true}, link.NewEstablishLinkWithPeer("", "remote"))
	if n := len(c.cleanupRefs); n != 0 {
		t.Fatalf("the controller retains %d references to a disposed directive", n)
	}
}

// BenchmarkDisposeDirectives measures disposing n watched directives.
func BenchmarkDisposeDirectives(b *testing.B) {
	for _, n := range []int{1_000, 10_000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			le := logrus.NewEntry(logrus.New())
			for b.Loop() {
				// Watch the directives.
				c, err := NewController(nil, le)
				if err != nil {
					b.Fatal(err)
				}
				dis := make([]*cleanupInstance, n)
				for i := range dis {
					dis[i] = &cleanupInstance{}
					c.handleEstablishLink(b.Context(), dis[i], link.NewEstablishLinkWithPeer("", "remote"))
				}

				// Dispose them from the middle out, which no list order favors.
				for i := range dis {
					di := dis[(i+n/2)%n]
					di.handler.HandleInstanceDisposed(di)
				}
			}
		})
	}
}
