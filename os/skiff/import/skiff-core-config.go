// Package os_skiff_import imports classic skiff-core config.yaml files into
// Spacewave OS s4fs container specifications (Phase 8).
package os_skiff_import

import (
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/ghodss/yaml"
	"github.com/s4wave/spacewave/os/boot"
	os_container "github.com/s4wave/spacewave/os/container"
)

// SkiffCoreConfig models the top-level containers map of skiff-core
// config.yaml.
type SkiffCoreConfig struct {
	// Containers maps container names to their skiff-core definitions.
	Containers map[string]*SkiffCoreContainer `json:"containers"`
}

// ParseSkiffCoreConfig parses a classic skiff-core YAML configuration and
// converts its containers into deterministic s4fs ContainerSpecs.
func ParseSkiffCoreConfig(yamlData []byte) ([]*os_container.ContainerSpec, error) {
	// Unmarshal the YAML into SkiffCoreConfig.
	var cfg SkiffCoreConfig
	if err := yaml.Unmarshal(yamlData, &cfg); err != nil {
		return nil, err
	}
	if len(cfg.Containers) == 0 {
		return nil, errors.New("skiff-import: config defines no containers")
	}

	// Convert containers in sorted name order so Flowgraph generation is stable.
	names := make([]string, 0, len(cfg.Containers))
	for name := range cfg.Containers {
		names = append(names, name)
	}
	sort.Strings(names)
	specs := make([]*os_container.ContainerSpec, 0, len(names))
	for _, name := range names {
		c := cfg.Containers[name]
		if c == nil {
			continue
		}
		mounts, err := parseSkiffMounts(c.Mounts)
		if err != nil {
			return nil, err
		}
		spec := &os_container.ContainerSpec{
			Name:       name,
			Image:      c.Image,
			Entrypoint: c.Entrypoint,
			Args:       c.Cmd,
			Env:        c.Env,
			WorkDir:    c.WorkingDir,
			Mounts:     mounts,
			Privileged: c.Privileged,
		}
		if err := spec.Validate(); err != nil {
			return nil, err
		}
		specs = append(specs, spec)
	}
	return specs, nil
}

// parseSkiffMounts parses skiff-core "source:target[:options]" mount strings,
// where options is a comma-separated list such as "ro,Z".
func parseSkiffMounts(raw []string) ([]os_container.MountSpec, error) {
	// Parse each colon-delimited mount entry into a MountSpec.
	out := make([]os_container.MountSpec, 0, len(raw))
	for _, entry := range raw {
		parts := strings.Split(entry, ":")
		if len(parts) < 2 || len(parts) > 3 {
			return nil, errors.New("skiff-import: invalid mount spec: " + entry)
		}
		ro := len(parts) == 3 && slices.Contains(strings.Split(parts[2], ","), "ro")
		out = append(out, os_container.MountSpec{
			Source:   parts[0],
			Target:   parts[1],
			Mode:     boot.DataMountDirect,
			ReadOnly: ro,
		})
	}
	return out, nil
}
