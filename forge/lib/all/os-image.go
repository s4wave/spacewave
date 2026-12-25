//go:build !js && !wasip1

package forge_lib

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller/resolver/static"
	os_devimage_build "github.com/s4wave/spacewave/os/devimage/build"
	os_image_build "github.com/s4wave/spacewave/os/image/build"
	os_image_name "github.com/s4wave/spacewave/os/image/name"
	os_image_sign "github.com/s4wave/spacewave/os/image/sign"
	os_release_publish "github.com/s4wave/spacewave/os/release/publish"
)

// addOSImageFactories registers the Spacewave OS image build, sign and
// release publish controllers, which read and write native s4db volumes.
func addOSImageFactories(b bus.Bus, sr *static.Resolver) {
	// Register them in the order an image passes through them.
	os_devimage_build.AddFactories(sr)
	os_image_build.AddFactories(sr)
	os_image_name.AddFactories(sr)
	os_image_sign.AddFactories(b, sr)
	os_release_publish.AddFactories(sr)
}
