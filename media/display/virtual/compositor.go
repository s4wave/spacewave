package virtual

import (
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
)

const (
	// DefaultWidth is the default virtual display width in pixels.
	DefaultWidth uint32 = 1280
	// DefaultHeight is the default virtual display height in pixels.
	DefaultHeight uint32 = 720
	// DefaultRefreshHz is the default virtual display refresh rate in Hz.
	DefaultRefreshHz uint32 = 30
	// DefaultWaylandDisplay is the default Wayland socket name inside sandboxes.
	DefaultWaylandDisplay = "wayland-0"
	// DefaultRuntimeDir is the default XDG_RUNTIME_DIR inside sandboxes.
	DefaultRuntimeDir = "/run/user/0"
)

// CompositorKind selects the headless Wayland compositor launched inside a
// graphical sandbox.
type CompositorKind string

const (
	// CompositorKWinHeadless launches nested KDE KWin with a virtual output.
	CompositorKWinHeadless CompositorKind = "kwin-headless"
	// CompositorWlrootsHeadless launches a wlroots compositor with the headless
	// backend enabled.
	CompositorWlrootsHeadless CompositorKind = "wlroots-headless"
)

// CompositorConfig configures one headless Wayland compositor session for a
// KVM VM or s4fs-ns graphical sandbox.
type CompositorConfig struct {
	// Kind selects nested KWin or wlroots headless mode; defaults to
	// CompositorWlrootsHeadless.
	Kind CompositorKind
	// Binary optionally overrides the compositor executable name or path.
	Binary string
	// Width is the virtual output width in pixels; defaults to DefaultWidth.
	Width uint32
	// Height is the virtual output height in pixels; defaults to DefaultHeight.
	Height uint32
	// RefreshHz is the virtual output refresh rate; defaults to DefaultRefreshHz.
	RefreshHz uint32
	// WaylandDisplay is the Wayland socket name; defaults to DefaultWaylandDisplay.
	WaylandDisplay string
	// RuntimeDir is XDG_RUNTIME_DIR inside the sandbox; defaults to DefaultRuntimeDir.
	RuntimeDir string
	// GPUCardReserved enables hardware DRM/VAAPI render-node wiring when true.
	GPUCardReserved bool
	// RenderNode is the optional DRM render node path (for example /dev/dri/renderD128).
	RenderNode string
	// ExtraEnv supplies additional KEY=VALUE environment entries.
	ExtraEnv map[string]string
}

// Normalize returns a copy of cfg with default dimensions, display name, and
// compositor kind filled in.
func (cfg CompositorConfig) Normalize() CompositorConfig {
	// Fill unset compositor kind, output dimensions, and Wayland runtime paths.
	if cfg.Kind == "" {
		cfg.Kind = CompositorWlrootsHeadless
	}
	if cfg.Width == 0 {
		cfg.Width = DefaultWidth
	}
	if cfg.Height == 0 {
		cfg.Height = DefaultHeight
	}
	if cfg.RefreshHz == 0 {
		cfg.RefreshHz = DefaultRefreshHz
	}
	if strings.TrimSpace(cfg.WaylandDisplay) == "" {
		cfg.WaylandDisplay = DefaultWaylandDisplay
	}
	if strings.TrimSpace(cfg.RuntimeDir) == "" {
		cfg.RuntimeDir = DefaultRuntimeDir
	}
	return cfg
}

// BuildCompositorLaunch builds the deterministic headless Wayland compositor
// launch specification for nested KWin or wlroots.
func BuildCompositorLaunch(cfg CompositorConfig) (*CompositorLaunch, error) {
	// Normalize defaults and prepare the shared Wayland environment map.
	n := cfg.Normalize()
	envMap := map[string]string{
		"XDG_RUNTIME_DIR":       n.RuntimeDir,
		"WAYLAND_DISPLAY":       n.WaylandDisplay,
		"XDG_SESSION_TYPE":      "wayland",
		"QT_QPA_PLATFORM":       "wayland",
		"GDK_BACKEND":           "wayland",
		"MOZ_ENABLE_WAYLAND":    "1",
		"NO_AT_BRIDGE":          "0",
		"GTK_MODULES":           "gail:atk-bridge",
		"SPACEWAVE_VIRTUAL_W":   strconv.FormatUint(uint64(n.Width), 10),
		"SPACEWAVE_VIRTUAL_H":   strconv.FormatUint(uint64(n.Height), 10),
		"SPACEWAVE_VIRTUAL_FPS": strconv.FormatUint(uint64(n.RefreshHz), 10),
	}
	if n.GPUCardReserved {
		envMap["LIBVA_DRIVER_NAME"] = "radeonsi"
		if strings.TrimSpace(n.RenderNode) != "" {
			envMap["WLR_DRM_DEVICES"] = n.RenderNode
		}
	} else {
		envMap["WLR_RENDERER"] = "pixman"
		envMap["LIBGL_ALWAYS_SOFTWARE"] = "1"
	}

	// Select binary and compositor-specific headless arguments and environment.
	var binary string
	var args []string
	switch n.Kind {
	case CompositorKWinHeadless:
		binary = strings.TrimSpace(n.Binary)
		if binary == "" {
			binary = "kwin_wayland"
		}
		args = []string{
			"--virtual",
			"--width", strconv.FormatUint(uint64(n.Width), 10),
			"--height", strconv.FormatUint(uint64(n.Height), 10),
			"--socket", n.WaylandDisplay,
			"--no-lockscreen",
			"--no-global-shortcuts",
		}
	case CompositorWlrootsHeadless:
		binary = strings.TrimSpace(n.Binary)
		if binary == "" {
			binary = "labwc"
		}
		envMap["WLR_BACKENDS"] = "headless"
		envMap["WLR_LIBINPUT_NO_DEVICES"] = "1"
		envMap["WLR_HEADLESS_OUTPUTS"] = "1"
		args = []string{"-s", n.WaylandDisplay}
	default:
		return nil, errors.Errorf("virtual display: unsupported compositor kind %q", n.Kind)
	}

	// Merge caller overrides and emit deterministic sorted KEY=VALUE entries.
	maps.Copy(envMap, n.ExtraEnv)
	keys := slices.Sorted(maps.Keys(envMap))
	env := make([]string, 0, len(keys))
	for _, k := range keys {
		env = append(env, k+"="+envMap[k])
	}
	return &CompositorLaunch{
		Kind:              n.Kind,
		Binary:            binary,
		Args:              args,
		Env:               env,
		WaylandSocketPath: filepath.Join(n.RuntimeDir, n.WaylandDisplay),
	}, nil
}
