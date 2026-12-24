//go:build !tinygo

package resource_root

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/directive"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	"github.com/s4wave/spacewave/testbed"
)

// statusScheduler is a PluginScheduler with one fixed status snapshot.
type statusScheduler struct {
	bldr_plugin.PluginScheduler
	// snapshot is the status every call returns.
	snapshot *bldr_plugin.PluginStatusSnapshot
}

// PluginStatus returns the fixed snapshot.
func (s *statusScheduler) PluginStatus() *bldr_plugin.PluginStatusSnapshot {
	return s.snapshot
}

// WaitPluginStatusChange waits for ctx, because the status never changes.
func (s *statusScheduler) WaitPluginStatusChange(ctx context.Context, _ *bldr_plugin.PluginStatusSnapshot) (*bldr_plugin.PluginStatusSnapshot, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// HandleDirective offers the scheduler to every lookup.
func (s *statusScheduler) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	if _, ok := di.GetDirective().(bldr_plugin.LookupPluginScheduler); !ok {
		return nil, nil
	}
	return directive.R(directive.NewValueResolver([]bldr_plugin.LookupPluginSchedulerValue{s}), nil)
}

// TestLoadInstalledAssetsNamesMissingBundle checks that a listener names a
// bundle the store lacks, and keeps waiting for one that is on its way.
func TestLoadInstalledAssetsNamesMissingBundle(t *testing.T) {
	for _, test := range []struct {
		// name describes the store.
		name string
		// row is the scheduler's selection for the app.
		row *bldr_plugin.PluginManifestRecoveryStatus
		// want is text the error must hold; empty expects the caller's deadline.
		want string
	}{
		{name: "empty store", row: &bldr_plugin.PluginManifestRecoveryStatus{PluginId: webAppPluginID}, want: "spacewave-app is not installed"},
		{name: "downloading", row: &bldr_plugin.PluginManifestRecoveryStatus{PluginId: webAppPluginID, DownloadManifestRef: "ref"}},
		{name: "not looked up yet", row: &bldr_plugin.PluginManifestRecoveryStatus{PluginId: webPkgPluginID}},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Offer the scheduler on a bus that never loads the assets.
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			defer cancel()
			tb, err := testbed.Default(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tb.Release()
			release, err := tb.Bus.AddHandler(&statusScheduler{snapshot: &bldr_plugin.PluginStatusSnapshot{
				ManifestRecovery: []*bldr_plugin.PluginManifestRecoveryStatus{test.row},
			}})
			if err != nil {
				t.Fatal(err)
			}
			defer release()

			// The grace period ends well before the caller's deadline.
			_, _, err = loadInstalledAssets(ctx, tb.Bus, webAppPluginID, 20*time.Millisecond)
			if test.want == "" {
				if err != context.DeadlineExceeded {
					t.Fatalf("load = %v, want the caller's deadline", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) || !strings.Contains(err.Error(), "import-manifest") {
				t.Fatalf("load = %v, want %q and the install command", err, test.want)
			}
		})
	}
}
