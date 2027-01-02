//go:build !tinygo

package bifrost_http_listener

import (
	"net/http"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	bifrost_http "github.com/s4wave/spacewave/net/http"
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
			// Serve bus lookups on the configured address.
			srv := &http.Server{
				Addr: cc.GetAddr(),
				Handler: bifrost_http.NewBusHandler(
					b,
					cc.GetClientId(),
					!cc.GetWait(),
				),
				ReadHeaderTimeout: time.Second * 10,
			}

			// Serve https when the config names a certificate and key.
			return NewControllerWithTLS(le, srv, cc.GetCertFile(), cc.GetKeyFile()), nil
		},
	)
}
