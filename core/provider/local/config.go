package provider_local

import (
	"net/url"
	"strings"
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/util/confparse"
)

// ConfigID is the id attached to the config objects.
var ConfigID = ControllerID

// Validate validates the configuration.
func (c *Config) Validate() error {
	if _, err := c.ParsePeerID(); err != nil {
		return errors.Wrap(err, "peer_id")
	}
	if _, err := c.ParseSignalingURL(); err != nil {
		return errors.Wrap(err, "signaling_url")
	}
	if _, err := c.ParseCheckpointDeadline(); err != nil {
		return errors.Wrap(err, "checkpoint_deadline")
	}
	return nil
}

// ParseCheckpointDeadline returns the deadline of the checkpoints this device
// signs, as NewBodyCheckpointer takes it: zero with checkpoint_count_only,
// sobject.CheckpointDeadline when checkpoint_deadline is empty, and the
// positive duration it names otherwise.
func (c *Config) ParseCheckpointDeadline() (time.Duration, error) {
	// Count-only has no deadline, and an empty one is the default.
	if c.GetCheckpointCountOnly() {
		return 0, nil
	}
	raw := strings.TrimSpace(c.GetCheckpointDeadline())
	if raw == "" {
		return sobject.CheckpointDeadline, nil
	}

	// Parse a positive duration.
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, err
	}
	if d <= 0 {
		return 0, errors.Errorf("deadline %v is not positive", d)
	}
	return d, nil
}

// ParseSignalingURL accepts an absolute HTTP(S) URL or an origin-relative path
// for browser signaling. An empty URL disables signaling for standalone local
// sessions.
func (c *Config) ParseSignalingURL() (*url.URL, error) {
	// Treat a blank signaling URL as signaling disabled.
	raw := strings.TrimSpace(c.GetSignalingUrl())
	if raw == "" {
		return nil, nil
	}

	// Parse the raw signaling URL before checking its shape.
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}

	// Accept an origin-relative path for browser signaling.
	if u.Scheme == "" && u.Host == "" && strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		return u, nil
	}

	// Require an absolute HTTP or HTTPS URL with a host.
	switch u.Scheme {
	case "http", "https":
	default:
		return nil, errors.Errorf("must be an absolute http or https URL or an origin-relative path, got %q", raw)
	}
	if u.Host == "" {
		return nil, errors.Errorf("must be an absolute http or https URL or an origin-relative path, got %q", raw)
	}
	return u, nil
}

// GetConfigID returns the unique string for this configuration type.
// This string is stored with the encoded config.
func (c *Config) GetConfigID() string {
	return ControllerID
}

// EqualsConfig checks if the config is equal to another.
func (c *Config) EqualsConfig(other config.Config) bool {
	return config.EqualsConfig(c, other)
}

// ParsePeerID parses the peer id field.
func (c *Config) ParsePeerID() (peer.ID, error) {
	return confparse.ParsePeerID(c.GetPeerId())
}

// _ is a type assertion.
var _ config.Config = (*Config)(nil)
