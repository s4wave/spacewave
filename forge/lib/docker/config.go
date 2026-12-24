package forge_lib_docker

import (
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	forge_lib_util_inputfs "github.com/s4wave/spacewave/forge/lib/util/inputfs"
)

// ConfigID is the string used to identify this config object.
const ConfigID = ControllerID

// Validate validates the configuration.
func (c *Config) Validate() error {
	// Validate the container image, resource requests, environments, and mounts.
	if err := validateImage(c.GetImage()); err != nil {
		return err
	}
	if c.GetMilliCpu() == 0 || c.GetMemoryBytes() == 0 {
		return errors.New("docker milli_cpu and memory_bytes requests must be set")
	}
	if err := c.GetCards().Validate(); err != nil {
		return errors.Wrap(err, "cards")
	}
	for _, device := range c.GetDevices() {
		if host, _, _ := strings.Cut(device, ":"); isCardDevice(host) {
			return errors.Errorf("devices: %s is a graphics card node; request cards instead", host)
		}
	}
	if err := validateEnvMap(c.GetDockerEnv()); err != nil {
		return errors.Wrap(err, "docker_env")
	}
	if err := validateEnvMap(c.GetEnv()); err != nil {
		return errors.Wrap(err, "env")
	}
	for _, mount := range c.GetMounts() {
		if mount.GetHostPath() == "" {
			return errors.New("mount host_path cannot be empty")
		}
		if mount.GetContainerPath() == "" {
			return errors.New("mount container_path cannot be empty")
		}
		if err := validateMountValue("mount host_path", mount.GetHostPath()); err != nil {
			return err
		}
		if err := validateMountValue("mount container_path", mount.GetContainerPath()); err != nil {
			return err
		}
	}

	// Each input declares a checkout directory, whose name ends the mount's
	// source, and an absolute container path.
	for name, path := range c.GetInputMounts() {
		if err := forge_lib_util_inputfs.ValidateName(name); err != nil {
			return errors.Wrap(err, "input_mounts")
		}
		if err := validateMountValue("input_mounts name", name); err != nil {
			return err
		}
		if !strings.HasPrefix(path, "/") {
			return errors.Errorf("input_mounts[%s]: container path must be absolute: %q", name, path)
		}
		if err := validateMountValue("input_mounts["+name+"]", path); err != nil {
			return err
		}
	}

	// Declared outputs need a directory to land in.
	if err := validateMountValue("output_dir", c.GetOutputDir()); err != nil {
		return err
	}
	return validateOutputs(c.GetOutputDir(), c.GetOutputs())
}

// validateMountValue refuses a value that Docker's --mount option, one CSV
// record, would not read back as written: one with a comma, a double quote or
// a control character such as a newline.
func validateMountValue(field, val string) error {
	if strings.ContainsFunc(val, func(r rune) bool { return r == ',' || r == '"' || unicode.IsControl(r) }) {
		return errors.Errorf("%s cannot contain a comma, double quote or control character: %q", field, val)
	}
	return nil
}

// isCardDevice reports whether a host device path is a graphics card node:
// under /dev/dri, the ROCm compute interface /dev/kfd, or an NVIDIA node. A
// container reaches a card only through a card request, so admission has
// reserved every card it uses.
func isCardDevice(host string) bool {
	host = path.Clean(host)
	return host == "/dev/kfd" || host == "/dev/dri" || strings.HasPrefix(host, "/dev/dri/") || strings.HasPrefix(host, "/dev/nvidia")
}

// validateOutputs requires an output directory for declared outputs, each a
// distinct plain file name within it.
func validateOutputs(dir string, outputs []string) error {
	// Require a mountable directory whenever outputs are declared.
	if len(outputs) == 0 {
		return nil
	}
	if dir == "" {
		return errors.New("output_dir must be set with outputs")
	}

	// Require each output to name one distinct file in the directory.
	seen := make(map[string]struct{}, len(outputs))
	for _, name := range outputs {
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
			return errors.Errorf("output name %q must be a plain file name", name)
		}
		if _, ok := seen[name]; ok {
			return errors.Errorf("output name %q is duplicated", name)
		}
		seen[name] = struct{}{}
	}
	return nil
}

// GetConfigID returns the unique string for this configuration type.
func (c *Config) GetConfigID() string {
	return ConfigID
}

// EqualsConfig checks if the other config is equal.
func (c *Config) EqualsConfig(other config.Config) bool {
	oc, ok := other.(*Config)
	return ok && c.EqualVT(oc)
}

// validateEnvMap rejects empty keys and keys containing '='.
func validateEnvMap(env map[string]string) error {
	for key := range env {
		if key == "" {
			return errors.New("key cannot be empty")
		}
		if strings.Contains(key, "=") {
			return errors.Errorf("key cannot contain =: %s", key)
		}
	}
	return nil
}

// sortedMapKeys returns the map keys in sorted order.
func sortedMapKeys(vals map[string]string) []string {
	keys := make([]string, 0, len(vals))
	for key := range vals {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// _ is a type assertion
var (
	_ config.Config = (*Config)(nil)
	_ block.Block   = (*Config)(nil)
)
