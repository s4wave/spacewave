package os_container

import (
	"slices"
	"strings"

	display_virtual "github.com/s4wave/spacewave/media/display/virtual"
)

// GraphicalProfile declares the optional headless Wayland compositor layer for
// graphical s4fs-ns containers and Spacewave OS guests.
type GraphicalProfile struct {
	// Name identifies this graphical profile (for example "headless-wayland").
	Name string
	// Compositor configures the nested KWin or wlroots headless Wayland session.
	Compositor display_virtual.CompositorConfig
}

// DefaultGraphicalProfile returns the standard headless Wayland graphical
// profile used by Spacewave OS KVM VMs and graphical s4fs-ns sandboxes.
func DefaultGraphicalProfile() *GraphicalProfile {
	return &GraphicalProfile{
		Name: "headless-wayland",
		Compositor: display_virtual.CompositorConfig{
			Kind:           display_virtual.CompositorWlrootsHeadless,
			Width:          display_virtual.DefaultWidth,
			Height:         display_virtual.DefaultHeight,
			RefreshHz:      display_virtual.DefaultRefreshHz,
			WaylandDisplay: display_virtual.DefaultWaylandDisplay,
			RuntimeDir:     display_virtual.DefaultRuntimeDir,
		},
	}
}

// ApplyGraphicalProfile merges the headless Wayland compositor environment into
// spec without overwriting explicit caller environment overrides.
func ApplyGraphicalProfile(spec *ContainerSpec, profile *GraphicalProfile) error {
	// Validate inputs and build the deterministic compositor launch environment.
	if spec == nil {
		return nil
	}
	if profile == nil {
		profile = DefaultGraphicalProfile()
	}
	launch, err := display_virtual.BuildCompositorLaunch(profile.Compositor)
	if err != nil {
		return err
	}

	// Preserve existing caller keys while filling in headless Wayland defaults.
	existing := make(map[string]struct{}, len(spec.Env))
	for _, entry := range spec.Env {
		if key, _, ok := strings.Cut(entry, "="); ok {
			existing[key] = struct{}{}
		}
	}
	profileEnv := append([]string{"SPACEWAVE_GRAPHICAL_PROFILE=" + profile.Name}, launch.Env...)
	for _, entry := range profileEnv {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if _, found := existing[key]; !found {
			spec.Env = append(spec.Env, entry)
			existing[key] = struct{}{}
		}
	}
	slices.Sort(spec.Env)
	return nil
}
