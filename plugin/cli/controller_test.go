package cli_plugin_test

import (
	"context"
	"errors"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	cli_plugin "github.com/s4wave/spacewave/plugin/cli"
)

// callerStream is a stream whose context carries the calling plugin.
type callerStream struct {
	srpc.Stream
	ctx context.Context
}

// Context returns the call's context.
func (s callerStream) Context() context.Context { return s.ctx }

// TestHostSetInvokerRefusesOtherPlugins checks that a plugin outside the host
// set reaches no method, because it could name another caller's resource.
func TestHostSetInvokerRefusesOtherPlugins(t *testing.T) {
	// Count the calls that reach the guarded service.
	var served int
	inv := cli_plugin.NewHostSetInvoker(srpc.InvokerFunc(func(string, string, srpc.Stream) (bool, error) {
		served++
		return true, nil
	}))

	// Call it as each kind of caller.
	for _, tc := range []struct {
		name   string
		caller *bldr_plugin.PluginCaller
		want   error
	}{
		{"page", nil, nil},
		{"host plugin", &bldr_plugin.PluginCaller{PluginId: "web", HostSet: true}, nil},
		{"other plugin", &bldr_plugin.PluginCaller{PluginId: "other"}, bldr_plugin.ErrNotHostPlugin},
	} {
		before := served
		ctx := bldr_plugin.WithPluginCaller(t.Context(), tc.caller)
		if _, err := inv.InvokeMethod("service", "Method", callerStream{ctx: ctx}); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
		if (served != before) != (tc.want == nil) {
			t.Errorf("%s: served=%v", tc.name, served != before)
		}
	}
}
