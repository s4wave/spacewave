package bifrost_rpc_access

import (
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	bifrost_rpc "github.com/s4wave/spacewave/net/rpc"
	"github.com/sirupsen/logrus"
)

// lookupInstance is a directive instance that carries only its directive.
type lookupInstance struct {
	directive.Instance
}

// GetDirective returns a service lookup.
func (lookupInstance) GetDirective() directive.Directive {
	return bifrost_rpc.NewLookupRpcService("test", "")
}

// lookupHandler accepts ClearValues alone.
type lookupHandler struct {
	directive.ResolverHandler
}

// ClearValues removes nothing.
func (lookupHandler) ClearValues() []uint32 { return nil }

// TestConcurrentLookupsRetrySeparately checks, under the race detector, that
// lookups failing at the same time share no retry state.
func TestConcurrentLookupsRetrySeparately(t *testing.T) {
	// Fail every attempt to reach the access service.
	log := logrus.New()
	log.SetOutput(io.Discard)
	c := NewClientController(
		logrus.NewEntry(log),
		controller.NewInfo("test", controller.MustParseVersion("0.0.1"), ""),
		func(context.Context, func()) (SRPCAccessRpcServiceClient, func(), error) {
			return nil, nil, errors.New("unreachable")
		},
		nil, nil, false, nil,
	)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := c.Execute(ctx); err != nil {
		t.Fatal(err)
	}

	// Retry several lookups at once.
	var wg sync.WaitGroup
	for range 8 {
		res, err := c.HandleDirective(ctx, lookupInstance{})
		if err != nil || len(res) != 1 {
			t.Fatalf("lookup has %d resolvers, err %v", len(res), err)
		}
		wg.Go(func() { _ = res[0].Resolve(ctx, lookupHandler{}) })
	}
	wg.Wait()
}

// TestUnmarshalComponentIDRejectsLongInput checks that an oversized component
// ID is refused even if it is well formed, since base58 decoding takes time
// quadratic in its length.
func TestUnmarshalComponentIDRejectsLongInput(t *testing.T) {
	long, err := NewLookupRpcServiceRequest(strings.Repeat("s", 5000), "").MarshalComponentID()
	if err != nil {
		t.Fatal(err)
	}
	if err := (&LookupRpcServiceRequest{}).UnmarshalComponentID(long); err == nil {
		t.Fatalf("a %d character component ID was accepted", len(long))
	}
}

// BenchmarkUnmarshalComponentIDLong measures refusing an oversized component ID.
func BenchmarkUnmarshalComponentIDLong(b *testing.B) {
	for _, n := range []int{5_000, 50_000} {
		b.Run("len="+strconv.Itoa(n), func(b *testing.B) {
			s := strings.Repeat("z", n)
			for b.Loop() {
				if err := (&LookupRpcServiceRequest{}).UnmarshalComponentID(s); err == nil {
					b.Fatal("decoded an oversized component ID")
				}
			}
		})
	}
}
