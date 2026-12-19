package forge_lib_skiffos_kconfig

import (
	"path/filepath"
	"strings"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	forge_lib_util_inputfs "github.com/s4wave/spacewave/forge/lib/util/inputfs"
)

// ConfigID identifies this Forge execution controller configuration.
const ConfigID = ControllerID

// InputSkiffOS identifies the optional SkiffOS source Repo input.
const InputSkiffOS = "skiffos"

// InputOverrides identifies the optional UnixFS directory input holding saved
// workspace override fragments.
const InputOverrides = "overrides"

// Validate checks that the native Kconfig resolve Step configuration specifies
// valid isolated paths and SkiffOS config selections.
func (c *Config) Validate() error {
	// Require absolute host paths for the read-only source and isolated scratch workspace.
	if !filepath.IsAbs(c.GetSkiffDir()) {
		return errors.Errorf("skiff_dir must be an absolute path: %q", c.GetSkiffDir())
	}
	if !filepath.IsAbs(c.GetScratchDir()) {
		return errors.Errorf("scratch_dir must be an absolute path: %q", c.GetScratchDir())
	}

	// Reject overlapping skiff_dir and scratch_dir in either direction.
	relScratch, err := filepath.Rel(c.GetSkiffDir(), c.GetScratchDir())
	if err == nil && relScratch != ".." && !strings.HasPrefix(relScratch, ".."+string(filepath.Separator)) {
		return errors.Errorf("scratch_dir %q must lie outside read-only skiff_dir %q", c.GetScratchDir(), c.GetSkiffDir())
	}
	relSkiff, err := filepath.Rel(c.GetScratchDir(), c.GetSkiffDir())
	if err == nil && relSkiff != ".." && !strings.HasPrefix(relSkiff, ".."+string(filepath.Separator)) {
		return errors.Errorf("skiff_dir %q must not lie inside scratch_dir %q", c.GetSkiffDir(), c.GetScratchDir())
	}

	// Validate workspace name, config list, and optional extra config inputs.
	ws := c.GetWorkspace()
	if ws != "" && (strings.ContainsAny(ws, "/\\") || strings.HasPrefix(ws, ".")) {
		return errors.Errorf("workspace must be a plain name: %q", ws)
	}
	if len(c.GetConfigs()) == 0 {
		return errors.New("configs: at least one SkiffOS config is required")
	}
	for i, conf := range c.GetConfigs() {
		if strings.TrimSpace(conf) == "" || strings.Contains(conf, ",") {
			return errors.Errorf("configs[%d]: invalid config %q", i, conf)
		}
	}
	for _, name := range c.GetExtraConfigInputs() {
		if name == InputSkiffOS || name == InputOverrides {
			return errors.Errorf("extra_config_inputs: reserved input name %q", name)
		}
		if err := forge_lib_util_inputfs.ValidateName(name); err != nil {
			return errors.Wrap(err, "extra_config_inputs")
		}
	}
	return nil
}

// GetConfigID returns the unique configuration type identifier.
func (c *Config) GetConfigID() string {
	return ConfigID
}

// EqualsConfig reports whether other is an identical Config.
func (c *Config) EqualsConfig(other config.Config) bool {
	oc, ok := other.(*Config)
	return ok && c.EqualVT(oc)
}

// _ is a type assertion.
var (
	_ config.Config = (*Config)(nil)
	_ block.Block   = (*Config)(nil)
)
