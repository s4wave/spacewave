// Package os_skiff_wifiaware defines the opt-in interactive Wi-Fi Aware
// bootstrap service configuration and systemd unit renderer for SkiffOS and
// Spacewave OS images.
package os_skiff_wifiaware

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/transport/wifiaware"
)

// BootstrapMode selects the Wi-Fi Aware first-boot enrollment mode.
type BootstrapMode string

const (
	// BootstrapModeInteractive runs the interactive six-emoji SAS nearby
	// pairing beacon so an operator can enroll a freshly flashed board without
	// Ethernet or nmap.
	BootstrapModeInteractive BootstrapMode = "interactive"
	// BootstrapModeUnattendedSigned is reserved for future signed pre-enrollment
	// and is explicitly rejected until Spacewave OS's signed pre-enrollment
	// contract exists.
	BootstrapModeUnattendedSigned BootstrapMode = "unattended-signed"

	// DefaultExecutable is the default path to the Spacewave CLI binary on SkiffOS.
	DefaultExecutable = "/usr/bin/spacewave"
	// DefaultStatePath is the default persistent Spacewave state directory on SkiffOS.
	DefaultStatePath = "/var/lib/spacewave"
	// DefaultEnrolledSentinelPath is the marker file whose presence suppresses
	// the first-boot Wi-Fi Aware bootstrap beacon after enrollment.
	DefaultEnrolledSentinelPath = "/var/lib/spacewave/.enrolled"
	// DefaultOptInSentinelPath is the opt-in sentinel file required by the
	// systemd unit before starting the interactive bootstrap beacon.
	DefaultOptInSentinelPath = "/etc/spacewave/wifiaware-bootstrap.enabled"
	// DefaultEnvironmentFilePath is the default systemd EnvironmentFile path.
	DefaultEnvironmentFilePath = "/etc/default/spacewave-wifiaware-bootstrap"

	// defaultRuntimeMaxMarginSeconds adds a small grace buffer above Timeout for
	// systemd's RuntimeMaxSec ceiling.
	defaultRuntimeMaxMarginSeconds = 10
)

// BootstrapConfig holds the opt-in interactive Wi-Fi Aware bootstrap settings
// for a SkiffOS or Spacewave OS image.
type BootstrapConfig struct {
	// Enabled controls whether the interactive Wi-Fi Aware bootstrap beacon is
	// opted in on boot. It defaults to false so boards never broadcast silently.
	Enabled bool
	// Mode selects the bootstrap flow. Only BootstrapModeInteractive is allowed.
	Mode BootstrapMode
	// Executable is the absolute path to the spacewave CLI binary.
	Executable string
	// StatePath is the absolute path to the board's persistent Spacewave state directory.
	StatePath string
	// EnrolledSentinelPath suppresses the bootstrap unit once the board is enrolled.
	EnrolledSentinelPath string
	// OptInSentinelPath is the file whose presence opts the systemd unit in at boot.
	OptInSentinelPath string
	// EnvironmentFilePath is the systemd EnvironmentFile loaded by the unit.
	EnvironmentFilePath string
	// Timeout bounds how long the pairing beacon stays active (capped at 10m).
	Timeout time.Duration
}

// DefaultBootstrapConfig returns the safe default SkiffOS bootstrap config
// with opt-in disabled and interactive SAS mode selected.
func DefaultBootstrapConfig() BootstrapConfig {
	return BootstrapConfig{
		Enabled:              false,
		Mode:                 BootstrapModeInteractive,
		Executable:           DefaultExecutable,
		StatePath:            DefaultStatePath,
		EnrolledSentinelPath: DefaultEnrolledSentinelPath,
		OptInSentinelPath:    DefaultOptInSentinelPath,
		EnvironmentFilePath:  DefaultEnvironmentFilePath,
		Timeout:              wifiaware.PairingBeaconTimeout,
	}
}

// Validate checks that c uses interactive mode, safe absolute paths without
// control characters, and a timeout within the 10-minute pairing beacon cap.
func (c BootstrapConfig) Validate() error {
	// Reject unattended signed bootstrap and any unknown mode.
	switch c.Mode {
	case BootstrapModeInteractive:
	case BootstrapModeUnattendedSigned:
		return ErrUnattendedBootstrapUnsupported
	default:
		return errors.Wrapf(ErrInvalidBootstrapMode, "%q", string(c.Mode))
	}

	// Bound the explicit nearby pairing beacon to between 1 second and 10 minutes.
	if c.Timeout < time.Second || c.Timeout > wifiaware.PairingBeaconTimeout {
		return errors.Wrapf(ErrBootstrapTimeoutOutOfRange, "got %s", c.Timeout)
	}

	// Require absolute paths without newline or carriage-return characters.
	paths := []struct {
		name string
		val  string
	}{
		{"executable", c.Executable},
		{"state path", c.StatePath},
		{"enrolled sentinel path", c.EnrolledSentinelPath},
		{"opt-in sentinel path", c.OptInSentinelPath},
		{"environment file path", c.EnvironmentFilePath},
	}
	for _, p := range paths {
		if strings.TrimSpace(p.val) == "" || !filepath.IsAbs(p.val) {
			return errors.Errorf("skiff wifiaware bootstrap: %s %q must be an absolute path", p.name, p.val)
		}
		if strings.ContainsAny(p.val, "\r\n") {
			return errors.Errorf("skiff wifiaware bootstrap: %s %q contains illegal newline", p.name, p.val)
		}
	}
	return nil
}

// CLIArgs returns the "spacewave" subcommand and flags wired to
// "spacewave pair nearby" when opt-in bootstrap is enabled.
func (c BootstrapConfig) CLIArgs() ([]string, error) {
	// Refuse to emit beacon arguments when opt-in bootstrap is disabled.
	if !c.Enabled {
		return nil, ErrBootstrapDisabled
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c.pairNearbyArgs(), nil
}

// pairNearbyArgs formats the spacewave CLI argument vector for interactive
// join-mode nearby pairing.
func (c BootstrapConfig) pairNearbyArgs() []string {
	return []string{
		"pair",
		"nearby",
		"--join",
		"--yes",
		"--state-path",
		c.StatePath,
		"--timeout",
		c.Timeout.String(),
	}
}

// FormatEnvFile renders /etc/default/spacewave-wifiaware-bootstrap for c.
func (c BootstrapConfig) FormatEnvFile() (string, error) {
	// Validate the configuration before writing any shell environment values.
	if err := c.Validate(); err != nil {
		return "", err
	}
	enabled := "0"
	if c.Enabled {
		enabled = "1"
	}

	// Emit header documentation explaining the opt-in interactive SAS contract.
	var b strings.Builder
	b.WriteString("# Spacewave OS opt-in interactive Wi-Fi Aware bootstrap configuration.\n")
	b.WriteString("# Disabled by default so freshly flashed boards never emit a silent pairing beacon.\n")
	b.WriteString("# To opt in on boot without Ethernet or nmap, set SPACEWAVE_WIFIAWARE_BOOTSTRAP=1\n")
	b.WriteString("# and create " + c.OptInSentinelPath + ".\n")
	b.WriteString("# Unattended signed bootstrap is explicitly out of scope until Spacewave OS's\n")
	b.WriteString("# signed pre-enrollment contract exists; only interactive SAS pairing is supported.\n")

	// Emit the key=value environment settings consumed by the systemd unit.
	b.WriteString("SPACEWAVE_WIFIAWARE_BOOTSTRAP=" + enabled + "\n")
	b.WriteString("SPACEWAVE_WIFIAWARE_BOOTSTRAP_MODE=" + string(c.Mode) + "\n")
	b.WriteString("SPACEWAVE_WIFIAWARE_BOOTSTRAP_TIMEOUT=" + c.Timeout.String() + "\n")
	b.WriteString("SPACEWAVE_WIFIAWARE_BOOTSTRAP_STATE_PATH=" + c.StatePath + "\n")
	b.WriteString("SPACEWAVE_WIFIAWARE_BOOTSTRAP_BIN=" + c.Executable + "\n")
	return b.String(), nil
}

// ParseBootstrapEnv parses a KEY=VALUE environment file (such as
// /etc/default/spacewave-wifiaware-bootstrap) overlaid onto DefaultBootstrapConfig.
func ParseBootstrapEnv(raw string) (BootstrapConfig, error) {
	// Start from safe defaults and apply recognized key=value assignments.
	cfg := DefaultBootstrapConfig()
	for line := range strings.SplitSeq(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		k, v, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		val := strings.Trim(strings.TrimSpace(v), "\"'")
		switch key {
		case "SPACEWAVE_WIFIAWARE_BOOTSTRAP":
			enabled, err := parseOptInBool(val)
			if err != nil {
				return BootstrapConfig{}, err
			}
			cfg.Enabled = enabled
		case "SPACEWAVE_WIFIAWARE_BOOTSTRAP_MODE":
			cfg.Mode = BootstrapMode(val)
		case "SPACEWAVE_WIFIAWARE_BOOTSTRAP_TIMEOUT":
			d, err := time.ParseDuration(val)
			if err != nil {
				return BootstrapConfig{}, errors.Wrapf(err, "skiff wifiaware bootstrap: parse timeout %q", val)
			}
			cfg.Timeout = d
		case "SPACEWAVE_WIFIAWARE_BOOTSTRAP_STATE_PATH":
			cfg.StatePath = val
		case "SPACEWAVE_WIFIAWARE_BOOTSTRAP_BIN":
			cfg.Executable = val
		}
	}

	// Validate the resulting config so invalid modes and timeouts fail eagerly.
	if err := cfg.Validate(); err != nil {
		return BootstrapConfig{}, err
	}
	return cfg, nil
}

// LoadBootstrapEnvFile reads and parses path if it exists. A missing file
// returns (DefaultBootstrapConfig(), false, nil) so opt-in remains disabled.
func LoadBootstrapEnvFile(path string) (BootstrapConfig, bool, error) {
	// Return safe disabled defaults when the environment file is absent.
	raw, err := os.ReadFile(path) //nolint:gosec // operator-configured bootstrap env path
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DefaultBootstrapConfig(), false, nil
		}
		return BootstrapConfig{}, false, err
	}
	cfg, err := ParseBootstrapEnv(string(raw))
	if err != nil {
		return BootstrapConfig{}, true, err
	}
	return cfg, true, nil
}

// RenderSystemdUnit renders and validates the SkiffOS/Spacewave OS systemd
// unit for the opt-in interactive Wi-Fi Aware bootstrap beacon.
func RenderSystemdUnit(cfg BootstrapConfig) (string, error) {
	// Validate configuration and build the safely quoted ExecStart command.
	if err := cfg.Validate(); err != nil {
		return "", err
	}
	argv := append([]string{cfg.Executable}, cfg.pairNearbyArgs()...)
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = quoteSystemdArg(arg)
	}
	runtimeMaxSec := int(cfg.Timeout.Seconds()) + defaultRuntimeMaxMarginSeconds

	// Write the Unit section with explicit opt-in and already-enrolled guards.
	var b strings.Builder
	b.WriteString("[Unit]\n")
	b.WriteString("Description=Spacewave OS Opt-In Interactive Wi-Fi Aware Bootstrap Beacon\n")
	b.WriteString("After=network.target wpa_supplicant.service\n")
	b.WriteString("Wants=wpa_supplicant.service\n")
	b.WriteString("ConditionPathExists=" + cfg.OptInSentinelPath + "\n")
	b.WriteString("ConditionPathExists=!" + cfg.EnrolledSentinelPath + "\n\n")

	// Write the Service execution command and environment configuration.
	b.WriteString("[Service]\n")
	b.WriteString("Type=simple\n")
	b.WriteString("EnvironmentFile=-" + cfg.EnvironmentFilePath + "\n")
	b.WriteString("Environment=" + quoteSystemdArg("SPACEWAVE_STATE_PATH="+cfg.StatePath) + "\n")
	b.WriteString("ExecStart=" + strings.Join(quoted, " ") + "\n")

	// Write bounding and hardening directives so the beacon never loops past Timeout.
	b.WriteString("Restart=no\n")
	b.WriteString("RuntimeMaxSec=" + strconv.Itoa(runtimeMaxSec) + "s\n")
	b.WriteString("UMask=0077\n")
	b.WriteString("NoNewPrivileges=yes\n")
	b.WriteString("PrivateTmp=yes\n\n")

	// Write the Install section targeting multi-user.target.
	b.WriteString("[Install]\n")
	b.WriteString("WantedBy=multi-user.target\n")
	rendered := b.String()
	if err := ValidateSystemdUnit(rendered); err != nil {
		return "", err
	}
	return rendered, nil
}

// ValidateSystemdUnit verifies that content contains the required sections,
// opt-in condition, enrolled guard, hardening directives, and interactive
// nearby pairing invocation.
func ValidateSystemdUnit(content string) error {
	// Require all mandatory sections, opt-in gates, and hardening directives.
	required := []string{
		"[Unit]",
		"[Service]",
		"[Install]",
		"ConditionPathExists=",
		"ConditionPathExists=!",
		"ExecStart=",
		"pair nearby --join --yes",
		"Restart=no",
		"RuntimeMaxSec=",
		"UMask=0077",
		"NoNewPrivileges=yes",
		"WantedBy=multi-user.target",
	}
	for _, needle := range required {
		if !strings.Contains(content, needle) {
			return errors.Errorf("skiff wifiaware bootstrap unit missing required directive %q", needle)
		}
	}

	// Ensure unattended signed bootstrap is never wired into the unit.
	if strings.Contains(content, string(BootstrapModeUnattendedSigned)) {
		return ErrUnattendedBootstrapUnsupported
	}
	return nil
}

// parseOptInBool parses explicit boolean opt-in flags ("1", "0", "true", "false").
func parseOptInBool(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off", "":
		return false, nil
	default:
		return false, errors.Errorf("skiff wifiaware bootstrap: invalid boolean opt-in value %q", raw)
	}
}

// quoteSystemdArg escapes systemd specifiers and quotes an ExecStart or Environment argument.
func quoteSystemdArg(arg string) string {
	// Escape systemd % specifiers before quoting spaces or special characters.
	arg = strings.ReplaceAll(arg, "%", "%%")
	if !strings.ContainsAny(arg, " \t\n\"\\'") {
		return arg
	}
	escaped := strings.ReplaceAll(arg, "\\", "\\\\")
	escaped = strings.ReplaceAll(escaped, "\"", "\\\"")
	return "\"" + escaped + "\""
}
