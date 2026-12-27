package resource_proxy_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/echo"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_proxy "github.com/s4wave/spacewave/bldr/resource/proxy"
)

// TestProxyReplaysTheNewestCall answers a Replay call and then a newer one of
// the same method, and completes the older one last. The next upstream gets the
// newer one.
func TestProxyReplaysTheNewestCall(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	// Serve a client through the proxy.
	first, second := newBackend(1), newBackend(2)
	client := serveRoot(t, ctx, resource_proxy.NewProxy(ctx, rules, func(context.Context) (resource.SRPCResourceServiceClient, error) {
		if !first.dead.Load() {
			return resource.NewSRPCResourceServiceClient(srpc.NewClient(first.open)), nil
		}
		return resource.NewSRPCResourceServiceClient(srpc.NewClient(second.open)), nil
	}))

	// Take the answer of the older call, and then make the newer one.
	older, err := client.NewStream(ctx, bindService, "Bind", &echo.EchoMsg{Body: "older"})
	if err != nil {
		t.Fatal(err)
	}
	defer older.Close()
	if err := older.MsgRecv(&echo.EchoMsg{}); err != nil {
		t.Fatal(err)
	}
	if err := client.ExecCall(ctx, bindService, "Bind", &echo.EchoMsg{Body: "newer"}, &echo.EchoMsg{}); err != nil {
		t.Fatal(err)
	}

	// Complete the older call. Its stream ends once the proxy has seen that.
	close(first.complete)
	if err := older.MsgRecv(&echo.EchoMsg{}); err == nil || ctx.Err() != nil {
		t.Fatalf("the older call did not end: %v", err)
	}

	// A call on the next upstream follows what the proxy sent again.
	first.kill()
	if _, err := echo.NewSRPCEchoerClient(client).Echo(ctx, &echo.EchoMsg{Body: "now"}); err != nil {
		t.Fatal(err)
	}
	if calls := second.callList(); !slices.Equal(calls, []string{"Bind newer", "Echo"}) {
		t.Fatalf("the next upstream got %v", calls)
	}
}
