package saucer

import (
	"os"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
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
			// Resolve the configured Saucer runtime identity.
			webRuntimeId := cc.GetWebRuntimeId()
			if webRuntimeId == "" {
				webRuntimeId = "default"
			}

			// Resolve the Saucer work directory before constructing its process.
			workdirPath := cc.GetWorkdirPath()
			if workdirPath == "" {
				var err error
				workdirPath, err = os.Getwd()
				if err != nil {
					return nil, err
				}
			}

			// Construct the Saucer controller.
			return NewController(
				le,
				b,
				cc.GetSaucerPath(),
				workdirPath,
				webRuntimeId,
				cc.GetSaucerFlags(),
				&SaucerInit{
					DevTools:      cc.GetDevTools(),
					BootstrapHtml: cc.GetBootstrapHtml(),
					EntrypointJs:  cc.GetEntrypointJs(),
					ExternalLinks: cc.GetExternalLinks(),
					AppName:       cc.GetAppName(),
					WindowTitle:   cc.GetWindowTitle(),
					WindowWidth:   cc.GetWindowWidth(),
					WindowHeight:  cc.GetWindowHeight(),
				},
			)
		},
	)
}
