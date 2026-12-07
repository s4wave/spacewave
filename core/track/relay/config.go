// Package track_relay relays one upstream track to many downstream viewers
// without decoding, re-encoding, or copying frame payloads.
package track_relay

import (
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
)

// ControllerID identifies the track relay controller.
const ControllerID = "spacewave/track/relay"

// ConfigID identifies the track relay controller configuration.
const ConfigID = ControllerID

// Validate checks that required peer and protocol IDs are valid.
func (c *Config) Validate() error {
	// Validate the downstream protocol ID served by this relay.
	if err := protocol.ID(c.GetProtocolId()).Validate(); err != nil {
		return errors.Wrap(err, "protocol_id")
	}

	// Validate the local and upstream IDs when an upstream source is configured.
	if c.GetUpstreamPeerId() != "" || c.GetUpstreamProtocolId() != "" {
		if _, err := peer.IDB58Decode(c.GetLocalPeerId()); err != nil {
			return errors.Wrap(err, "local_peer_id")
		}
		if _, err := peer.IDB58Decode(c.GetUpstreamPeerId()); err != nil {
			return errors.Wrap(err, "upstream_peer_id")
		}
		if err := protocol.ID(c.GetUpstreamProtocolId()).Validate(); err != nil {
			return errors.Wrap(err, "upstream_protocol_id")
		}
	}
	return nil
}

// GetConfigID returns the track relay configuration ID.
func (c *Config) GetConfigID() string {
	return ConfigID
}

// EqualsConfig reports whether other selects the same relay configuration.
func (c *Config) EqualsConfig(other config.Config) bool {
	o, ok := other.(*Config)
	return ok && c.EqualVT(o)
}

// _ is a type assertion.
var _ config.Config = (*Config)(nil)
