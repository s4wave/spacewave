package provider_local

import (
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/sobject"
)

// TestConfigCheckpointDeadline covers the checkpoint deadline each config
// names: count-only overrides it, empty is the default, and a duration that
// does not parse or is not positive is refused.
func TestConfigCheckpointDeadline(t *testing.T) {
	// Accepted configs and the deadline each names.
	for _, tc := range []struct {
		conf *Config
		want time.Duration
	}{
		{&Config{}, sobject.CheckpointDeadline},
		{&Config{CheckpointDeadline: "30s"}, 30 * time.Second},
		{&Config{CheckpointCountOnly: true}, 0},
		{&Config{CheckpointCountOnly: true, CheckpointDeadline: "30s"}, 0},
	} {
		got, err := tc.conf.ParseCheckpointDeadline()
		if err != nil || got != tc.want {
			t.Fatalf("%v: deadline %v, %v, want %v", tc.conf, got, err, tc.want)
		}
	}

	// Refused deadlines.
	for _, raw := range []string{"30", "0s", "-1s"} {
		if err := (&Config{CheckpointDeadline: raw}).Validate(); err == nil {
			t.Fatalf("checkpoint deadline %q accepted", raw)
		}
	}
}

// TestConfigSignalingURL covers the browser's same-origin signaling configuration
// and the absolute endpoints used by native runtimes.
func TestConfigSignalingURL(t *testing.T) {
	for _, raw := range []string{"", "/", "/cloud", "https://spacewave.app", "http://localhost:8080"} {
		t.Run(raw, func(t *testing.T) {
			conf := &Config{SignalingUrl: raw}
			if err := conf.Validate(); err != nil {
				t.Fatalf("valid signaling URL %q rejected: %v", raw, err)
			}
		})
	}
	for _, raw := range []string{"cloud", "//other.example", "///other.example", "https:/cloud", "ftp://cloud.example", "/%zz"} {
		t.Run(raw, func(t *testing.T) {
			conf := &Config{SignalingUrl: raw}
			if err := conf.Validate(); err == nil {
				t.Fatalf("invalid signaling URL %q accepted", raw)
			}
		})
	}
}
