//go:build !js && !wasip1

package service

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pkg/errors"
)

// EnsurePrivateStateDirs creates statePath and logDir with strict 0700
// permissions and verifies neither directory is group- or world-accessible.
func EnsurePrivateStateDirs(statePath, logDir string) error {
	// Validate that statePath is non-empty and canonicalize it.
	if strings.TrimSpace(statePath) == "" {
		return errors.New("state path is required")
	}
	dirs := []string{statePath}
	if strings.TrimSpace(logDir) != "" {
		dirs = append(dirs, logDir)
	}

	// Create each directory and tighten permissions to 0700.
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return errors.Wrapf(err, "create private directory %q", dir)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			return errors.Wrapf(err, "chmod 0700 on %q", dir)
		}
		info, err := os.Stat(dir)
		if err != nil {
			return errors.Wrapf(err, "stat private directory %q", dir)
		}
		if !info.IsDir() {
			return errors.Errorf("path %q is not a directory", dir)
		}
		if info.Mode().Perm()&0o077 != 0 {
			return errors.Errorf("directory %q has overly permissive mode %04o; expected 0700", dir, info.Mode().Perm())
		}
	}
	return nil
}

// UnitPath returns the user-level manifest path under homeDir for cfg.
func UnitPath(cfg Config, homeDir string) (string, error) {
	// Require a resolved home directory so manifests never land in relative paths.
	if strings.TrimSpace(homeDir) == "" {
		return "", errors.New("home directory is required")
	}
	label := cfg.effectiveLabel()
	if err := validateServiceLabel(label); err != nil {
		return "", err
	}
	switch cfg.effectivePlatform() {
	case PlatformDarwin:
		return filepath.Join(homeDir, "Library", "LaunchAgents", label+".plist"), nil
	case PlatformLinux:
		unit := label
		if !strings.HasSuffix(unit, ".service") {
			unit += ".service"
		}
		return filepath.Join(homeDir, ".config", "systemd", "user", unit), nil
	default:
		return "", errors.Errorf("unsupported service platform %q", cfg.effectivePlatform())
	}
}

// validateConfig checks required Config fields before rendering a manifest.
func validateConfig(cfg Config) (Config, error) {
	// Require an absolute executable path and state directory without control characters.
	if strings.TrimSpace(cfg.Executable) == "" {
		return cfg, errors.New("service executable path is required")
	}
	if !filepath.IsAbs(cfg.Executable) {
		return cfg, errors.Errorf("service executable path %q must be absolute", cfg.Executable)
	}
	if strings.TrimSpace(cfg.StatePath) == "" {
		return cfg, errors.New("service state path is required")
	}
	if !filepath.IsAbs(cfg.StatePath) {
		return cfg, errors.Errorf("service state path %q must be absolute", cfg.StatePath)
	}
	if cfg.LogDir == "" {
		cfg.LogDir = filepath.Join(cfg.StatePath, "logs")
	}

	// Reject newline/carriage-return characters to prevent INI/plist injection.
	fields := append([]string{cfg.Executable, cfg.StatePath, cfg.SocketPath, cfg.LogDir, cfg.Label}, cfg.ExtraArgs...)
	for _, val := range fields {
		if strings.ContainsAny(val, "\r\n") {
			return cfg, errors.Errorf("service config value %q contains illegal newline character", val)
		}
	}
	return cfg, nil
}

// RenderLaunchdPlist renders a macOS user LaunchAgent XML property list for cfg.
func RenderLaunchdPlist(cfg Config) (string, error) {
	// Validate configuration fields and assemble the argument list.
	cfg, err := validateConfig(cfg)
	if err != nil {
		return "", err
	}
	label := cfg.effectiveLabel()
	argv := append([]string{cfg.Executable}, cfg.serveArgs()...)
	stdoutPath := filepath.Join(cfg.LogDir, "service.out.log")
	stderrPath := filepath.Join(cfg.LogDir, "service.err.log")

	// Write the plist header, label, and program arguments.
	var buf bytes.Buffer
	buf.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n")
	buf.WriteString("<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
	buf.WriteString("<plist version=\"1.0\">\n<dict>\n")
	writePlistKeyString(&buf, "Label", label)
	writePlistArray(&buf, "ProgramArguments", argv)

	// Write lifecycle supervision flags and interactive process type.
	buf.WriteString("  <key>RunAtLoad</key>\n  <true/>\n")
	buf.WriteString("  <key>KeepAlive</key>\n  <dict>\n    <key>SuccessfulExit</key>\n    <false/>\n  </dict>\n")
	buf.WriteString("  <key>ProcessType</key>\n  <string>Interactive</string>\n")

	// Write environment variables and private log file destinations.
	buf.WriteString("  <key>EnvironmentVariables</key>\n  <dict>\n")
	writePlistNestedKeyString(&buf, "SPACEWAVE_STATE_PATH", cfg.StatePath)
	buf.WriteString("  </dict>\n")
	writePlistKeyString(&buf, "StandardOutPath", stdoutPath)
	writePlistKeyString(&buf, "StandardErrorPath", stderrPath)
	buf.WriteString("</dict>\n</plist>\n")
	return buf.String(), nil
}

// ValidateLaunchdPlist verifies that content is well-formed XML containing the
// required LaunchAgent keys for spacewave serve.
func ValidateLaunchdPlist(content string) error {
	// Parse XML tokens strictly to guarantee syntactic validity.
	dec := xml.NewDecoder(strings.NewReader(content))
	for {
		if _, err := dec.Token(); err != nil {
			if err.Error() == "EOF" {
				break
			}
			return errors.Wrap(err, "invalid launchd plist XML")
		}
	}

	// Verify essential LaunchAgent directives are present.
	required := []string{"<key>Label</key>", "<key>ProgramArguments</key>", "<key>RunAtLoad</key>", "<key>KeepAlive</key>", "<string>serve</string>"}
	for _, needle := range required {
		if !strings.Contains(content, needle) {
			return errors.Errorf("launchd plist missing required element %s", needle)
		}
	}
	return nil
}

// RenderSystemdUnit renders a Linux systemd --user service unit for cfg.
func RenderSystemdUnit(cfg Config) (string, error) {
	// Validate configuration fields and quote ExecStart arguments safely.
	cfg, err := validateConfig(cfg)
	if err != nil {
		return "", err
	}
	argv := append([]string{cfg.Executable}, cfg.serveArgs()...)
	quoted := make([]string, 0, len(argv))
	for _, arg := range argv {
		quoted = append(quoted, quoteSystemdArg(arg))
	}

	// Write the Unit section describing ordering after network readiness.
	var b strings.Builder
	b.WriteString("[Unit]\n")
	b.WriteString("Description=Spacewave Standing Runtime Daemon\n")
	b.WriteString("After=network-online.target\n\n")

	// Write the Service section with strict UMask=0077 and restart policy.
	b.WriteString("[Service]\n")
	b.WriteString("Type=simple\n")
	fmt.Fprintf(&b, "ExecStart=%s\n", strings.Join(quoted, " "))
	fmt.Fprintf(&b, "Environment=%s\n", quoteSystemdArg("SPACEWAVE_STATE_PATH="+cfg.StatePath))
	b.WriteString("Restart=on-failure\n")
	b.WriteString("RestartSec=1s\n")
	b.WriteString("UMask=0077\n\n")

	// Write the Install section targeting the user's default target.
	b.WriteString("[Install]\n")
	b.WriteString("WantedBy=default.target\n")
	return b.String(), nil
}

// ValidateSystemdUnit verifies that content contains the required sections and
// hardening directives for a user-level spacewave.service unit.
func ValidateSystemdUnit(content string) error {
	// Require all three standard systemd sections and strict umask.
	required := []string{"[Unit]", "[Service]", "[Install]", "ExecStart=", "UMask=0077", "Restart=on-failure", "serve"}
	for _, needle := range required {
		if !strings.Contains(content, needle) {
			return errors.Errorf("systemd unit missing required directive %q", needle)
		}
	}
	return nil
}

// Render renders and validates the manifest for cfg's target platform.
func Render(cfg Config) (string, error) {
	switch cfg.effectivePlatform() {
	case PlatformDarwin:
		out, err := RenderLaunchdPlist(cfg)
		if err != nil {
			return "", err
		}
		return out, ValidateLaunchdPlist(out)
	case PlatformLinux:
		out, err := RenderSystemdUnit(cfg)
		if err != nil {
			return "", err
		}
		return out, ValidateSystemdUnit(out)
	default:
		return "", errors.Errorf("unsupported service platform %q", cfg.effectivePlatform())
	}
}

// writePlistArray writes a plist key whose value is an array of XML-escaped strings.
func writePlistArray(buf *bytes.Buffer, key string, values []string) {
	// Emit the array key and each escaped string item.
	buf.WriteString("  <key>")
	_ = xml.EscapeText(buf, []byte(key))
	buf.WriteString("</key>\n  <array>\n")
	for _, val := range values {
		buf.WriteString("    <string>")
		_ = xml.EscapeText(buf, []byte(val))
		buf.WriteString("</string>\n")
	}
	buf.WriteString("  </array>\n")
}

// writePlistKeyString writes a top-level plist key/string pair.
func writePlistKeyString(buf *bytes.Buffer, key, val string) {
	// Emit the XML-escaped key followed by its string value.
	buf.WriteString("  <key>")
	_ = xml.EscapeText(buf, []byte(key))
	buf.WriteString("</key>\n  <string>")
	_ = xml.EscapeText(buf, []byte(val))
	buf.WriteString("</string>\n")
}

// writePlistNestedKeyString writes a nested dict key/string pair.
func writePlistNestedKeyString(buf *bytes.Buffer, key, val string) {
	// Emit the indented XML-escaped key followed by its string value.
	buf.WriteString("    <key>")
	_ = xml.EscapeText(buf, []byte(key))
	buf.WriteString("</key>\n    <string>")
	_ = xml.EscapeText(buf, []byte(val))
	buf.WriteString("</string>\n")
}

// validateServiceLabel ensures a service label is a single safe filename component.
func validateServiceLabel(label string) error {
	if label == "" || label == "." || label == ".." ||
		strings.ContainsAny(label, "/\\\x00\r\n") ||
		strings.Contains(label, "..") {
		return errors.Errorf("invalid service label %q", label)
	}
	return nil
}

// quoteSystemdArg escapes systemd specifiers and quotes an ExecStart or Environment argument.
func quoteSystemdArg(arg string) string {
	// Quote an empty argument explicitly so systemd preserves the empty word.
	if arg == "" {
		return `""`
	}

	// Escape systemd % specifiers and $ variable expansions before quoting.
	arg = strings.ReplaceAll(arg, "%", "%%")
	arg = strings.ReplaceAll(arg, "$", "$$")
	if !strings.ContainsAny(arg, " \t\n\"\\'") {
		return arg
	}
	escaped := strings.ReplaceAll(arg, "\\", "\\\\")
	escaped = strings.ReplaceAll(escaped, "\"", "\\\"")
	return "\"" + escaped + "\""
}
