package electron

import (
	"os"
	"runtime"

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
			// Default the web runtime ID when unset.
			webRuntimeId := cc.GetWebRuntimeId()
			if webRuntimeId == "" {
				webRuntimeId = "default"
			}

			// Default the workdir path to the current directory.
			workdirPath := cc.GetWorkdirPath()
			if workdirPath == "" {
				var err error
				workdirPath, err = os.Getwd()
				if err != nil {
					return nil, err
				}
			}

			// Construct the Electron controller.
			return NewController(
				le,
				b,
				cc.GetElectronPath(),
				workdirPath,
				cc.GetRendererPath(),
				webRuntimeId,
				cc.GetElectronFlags(),
				&ElectronInit{
					ExternalLinks:             cc.GetExternalLinks(),
					AppId:                     cc.GetAppId(),
					AppName:                   cc.GetAppName(),
					WindowTitle:               cc.GetWindowTitle(),
					WindowWidth:               cc.GetWindowWidth(),
					WindowHeight:              cc.GetWindowHeight(),
					DevTools:                  cc.GetDevTools(),
					ThemeSource:               cc.GetThemeSource(),
					QuitPolicy:                cc.GetQuitPolicy(),
					DesktopPresencePolicy:     effectiveDesktopPresencePolicy(cc.GetDesktopPresencePolicy(), runtime.GOOS),
					TrayIconPath:              cc.GetTrayIconPath(),
					MacosTemplateTrayIconPath: cc.GetMacosTemplateTrayIconPath(),
					ManagedCliRelease:         cc.GetManagedCliRelease().CloneVT(),
				},
			)
		},
	)
}
