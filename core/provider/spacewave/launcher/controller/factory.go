package spacewave_launcher_controller

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/provider/spacewave/launcher/configresolve"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/util/confparse"
	"github.com/sirupsen/logrus"
)

// NewFactory builds the controller factory.
func NewFactory(b bus.Bus) controller.Factory {
	return bus.NewBusFactory(
		b,
		ConfigID,
		Version,
		func() *Config {
			return &Config{}
		},
		func(le *logrus.Entry, b bus.Bus, cc *Config) (controller.Controller, error) {
			// Validate the controller configuration.
			if err := cc.Validate(); err != nil {
				return nil, err
			}

			// Construct the controller instance.
			endpointFetchDisabled := cc.GetDisableEndpointFetch()
			distPeerIDs, err := ResolveDistPeerIDs(cc)
			if err != nil {
				return nil, errors.Wrap(err, "resolve dist_peer_ids")
			}
			if len(distPeerIDs) == 0 {
				return nil, errors.New("dist_peer_ids: no peer IDs from config or build-time embedding")
			}
			endpoints, err := ResolveEndpoints(cc)
			if err != nil {
				return nil, errors.Wrap(err, "resolve endpoints")
			}
			if len(endpoints) == 0 && !endpointFetchDisabled {
				return nil, errors.New("endpoints: no DistConfig endpoints from config or build-time embedding")
			}
			return NewController(le, b, cc, distPeerIDs, endpoints), nil
		},
	)
}

// ResolveEndpoints returns Config.Endpoints when provided, otherwise the
// production build-time defaults. Config values replace defaults so
// release-owned overlays do not inherit production endpoints.
func ResolveEndpoints(conf *Config) ([]*HttpEndpoint, error) {
	// Collect the configured endpoint URLs.
	_, endps, err := conf.ParseEndpointURLs()
	if err != nil {
		return nil, err
	}
	configURLs := make([]string, 0, len(endps))
	for _, endp := range endps {
		configURLs = append(configURLs, endp.GetUrl())
	}

	// Resolve them against the build-time defaults, and wrap each result.
	resolved, err := configresolve.ResolveEndpoints(
		conf.GetDisableEndpointFetch(),
		configURLs,
		BuildTimeDistConfigEndpoints,
	)
	if err != nil {
		return nil, err
	}
	endpoints := make([]*HttpEndpoint, 0, len(resolved))
	for _, u := range resolved {
		endpoints = append(endpoints, &HttpEndpoint{Url: u})
	}
	return endpoints, nil
}

// ResolveDistPeerIDs returns Config.DistPeerIds when provided, otherwise the
// production build-time defaults. Config values replace defaults so
// release-owned overlays do not inherit production signer trust.
func ResolveDistPeerIDs(conf *Config) ([]peer.ID, error) {
	ids := configresolve.ResolveDistPeerIDs(conf.GetDistPeerIds(), BuildTimeDistPeerIDs)
	parsed, err := confparse.ParsePeerIDs(ids, false)
	if err != nil {
		if len(conf.GetDistPeerIds()) == 0 {
			return nil, errors.Wrap(err, "build-time peer ids")
		}
		return nil, err
	}
	return parsed, nil
}
