//go:build !tinygo && !js && !wasip1

package s4wave_forge_world

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	os_image_build "github.com/s4wave/spacewave/os/image/build"
	os_image_sign "github.com/s4wave/spacewave/os/image/sign"
	os_release_publish "github.com/s4wave/spacewave/os/release/publish"
)

// osImageFactories returns the Spacewave OS image build, sign and release
// publish factories. They read and write native s4db volumes, so a worker
// serves them only in a native build.
func osImageFactories(b bus.Bus) []controller.Factory {
	return []controller.Factory{
		os_image_build.NewFactory(),
		os_image_sign.NewFactory(b),
		os_release_publish.NewFactory(),
	}
}
