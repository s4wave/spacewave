package forge_lib_sandbox

import (
	"slices"
	"strings"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	forge_lib_util_inputfs "github.com/s4wave/spacewave/forge/lib/util/inputfs"
)

// ConfigID is the unique identifier for the unified sandbox controller config.
const ConfigID = ControllerID

// Validate checks that Config carries a valid SandboxSpec, input mounts, and
// declared outputs.
func (c *Config) Validate() error {
	// Validate the embedded SandboxSpec.
	if c == nil || c.GetSpec().SizeVT() == 0 {
		return errors.New("sandbox config spec is required")
	}
	if err := c.GetSpec().Validate(); err != nil {
		return err
	}

	// Validate optional root input name and input mounts.
	if rootInput := c.GetRootInput(); rootInput != "" {
		if err := forge_lib_util_inputfs.ValidateName(rootInput); err != nil {
			return errors.Wrap(err, "root_input")
		}
	}
	for name, target := range c.GetInputMounts() {
		if err := forge_lib_util_inputfs.ValidateName(name); err != nil {
			return errors.Wrap(err, "input_mounts")
		}
		if !strings.HasPrefix(target, "/") {
			return errors.Errorf("input_mounts[%s]: path must be absolute: %q", name, target)
		}
	}

	// Validate declared output directory and output names.
	if len(c.GetOutputs()) == 0 && len(c.GetOutputTrees()) == 0 {
		return nil
	}
	if !strings.HasPrefix(c.GetOutputDir(), "/") {
		return errors.New("output_dir must be an absolute path when outputs are declared")
	}
	if slices.Contains(c.GetOutputTrees(), "exit_code") {
		return errors.New("output tree name exit_code is reserved")
	}
	names := slices.Concat(c.GetOutputs(), c.GetOutputTrees())
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
			return errors.Errorf("output name %q must be a plain file name", name)
		}
		if _, dup := seen[name]; dup {
			return errors.Errorf("output name %q is duplicated", name)
		}
		seen[name] = struct{}{}
	}
	return nil
}

// GetConfigID returns the unique configuration type identifier.
func (c *Config) GetConfigID() string {
	return ConfigID
}

// EqualsConfig reports whether other is an equal sandbox configuration.
func (c *Config) EqualsConfig(other config.Config) bool {
	oc, ok := other.(*Config)
	return ok && c.EqualVT(oc)
}

// _ is a type assertion
var (
	_ config.Config = (*Config)(nil)
	_ block.Block   = (*Config)(nil)
)
