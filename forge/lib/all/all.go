package forge_lib

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller/resolver/static"

	forge_git "github.com/s4wave/spacewave/forge/lib/git"
	forge_kvtx "github.com/s4wave/spacewave/forge/lib/kvtx"
	forge_skiffos "github.com/s4wave/spacewave/forge/lib/skiffos"
	forge_skiffos_audit "github.com/s4wave/spacewave/forge/lib/skiffos/audit"
	forge_skiffos_update "github.com/s4wave/spacewave/forge/lib/skiffos/update"
	forge_util "github.com/s4wave/spacewave/forge/lib/util"
	forge_v86 "github.com/s4wave/spacewave/forge/lib/v86"
	s4wave_scene_capture "github.com/s4wave/spacewave/sdk/scene/capture"
)

// AddFactories adds factories to an existing static resolver.
func AddFactories(b bus.Bus, sr *static.Resolver) {
	// Register the general library controllers.
	forge_kvtx.AddFactories(b, sr)
	forge_git.AddFactories(b, sr)
	forge_util.AddFactories(b, sr)
	forge_v86.AddFactories(b, sr)
	s4wave_scene_capture.AddFactories(b, sr)

	// Register the SkiffOS and Spacewave OS build controllers. The Spacewave
	// OS image controllers read and write native volumes, so only native
	// builds register them.
	forge_skiffos.AddFactories(sr)
	forge_skiffos_audit.AddFactories(sr)
	forge_skiffos_update.AddFactories(sr)
	addOSImageFactories(b, sr)
}
