package testbed

import (
	"os"

	world_block "github.com/s4wave/spacewave/db/world/block"
)

// WorldFormatEnv names the environment variable that picks the format of the
// Worlds a testbed, a seeded test or a benchmark builds: a WorldFormat name
// such as WORLD_FORMAT_NODE_GRAPH. Unset, they build the newest format. It
// lets one test or benchmark run cover each format a stored World may have.
const WorldFormatEnv = "SPACEWAVE_WORLD_TEST_FORMAT"

// WorldFormat returns the format WorldFormatEnv picks, or the newest. It
// panics on a name that is no format, so a misspelled run fails at once.
func WorldFormat() world_block.WorldFormat {
	// Build the newest format unless the variable names one.
	name := os.Getenv(WorldFormatEnv)
	if name == "" {
		return world_block.NewestWorldFormat
	}

	// Refuse a name that is no format.
	format, ok := world_block.WorldFormat_value[name]
	if !ok {
		panic(WorldFormatEnv + ": unknown World format " + name)
	}
	return world_block.WorldFormat(format)
}
