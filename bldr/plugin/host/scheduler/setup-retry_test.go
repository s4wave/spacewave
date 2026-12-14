package plugin_host_scheduler

import (
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/util/backoff"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/sirupsen/logrus"
)

// TestPluginSetupFailureReportsAndRetries checks that a held plugin binding
// whose setup fails records the failure on the plugin status and retries it
// with backoff, and that releasing the last reference ends the retries.
func TestPluginSetupFailureReportsAndRetries(t *testing.T) {
	// Open a World testbed for the scheduler controller.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// An empty object key fails every manifest store creation.
	conf := NewConfig(
		"",
		tb.EngineID,
		"",
		tb.EngineVolumeID,
		tb.Volume.GetPeerID().String(),
		true,
		false,
		false,
	)
	conf.FetchBackoff = &backoff.Backoff{
		BackoffKind: backoff.BackoffKind_BackoffKind_EXPONENTIAL,
		Exponential: &backoff.Exponential{InitialInterval: 5, MaxInterval: 10},
	}
	ctrl := NewController(logrus.NewEntry(logrus.New()), tb.Bus, conf)
	ctrl.pluginInstances.SetContext(ctx, true)
	defer ctrl.pluginInstances.ClearContext()

	// Hold the plugin and wait for two recorded setup failures.
	_, relRef := ctrl.AddPluginReference("test-plugin", "")
	key := pluginInstanceKey("test-plugin", "")
	failures := make(map[string]struct{})
	deadline := time.Now().Add(10 * time.Second)
	for len(failures) < 2 {
		if time.Now().After(deadline) {
			relRef()
			t.Fatalf("recorded %d setup failures, want a retried failure", len(failures))
		}
		if row := ctrl.pluginStatus.plugin(key); row != nil && row.GetLastErrorAt() != nil {
			if !strings.HasPrefix(row.GetLastErrorMessage(), "manifest store: ") {
				relRef()
				t.Fatalf("setup failure reported as %q", row.GetLastErrorMessage())
			}
			failures[row.GetLastErrorAt().String()] = struct{}{}
		}
		time.Sleep(time.Millisecond)
	}

	// Releasing the last reference removes the binding and its retry.
	relRef()
	if _, ok := ctrl.pluginInstances.GetKey(pluginReference{pluginID: "test-plugin"}); ok {
		t.Fatal("released plugin binding is still present")
	}
}
