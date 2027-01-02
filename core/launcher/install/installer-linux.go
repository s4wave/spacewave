//go:build linux

package launcher_install

import (
	"bytes"
	_ "embed"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/pkg/errors"
)

// embeddedIconPNG holds the application PNG icon installed into XDG hicolor.
//
//go:embed icon-linux.png
var embeddedIconPNG []byte

// EmbeddedHelper returns the helper executable embedded in this launcher, or
// nil when the build placed none. A launcher without a helper never installs
// itself.
func EmbeddedHelper() []byte {
	data, err := fs.ReadFile(helperFS, path.Join(helperDir, helperName))
	if err != nil {
		return nil
	}
	return data
}

// EmbeddedVersion returns the release version stamped into this launcher, or an
// empty string for unstamped development builds.
func EmbeddedVersion() string {
	data, err := fs.ReadFile(helperFS, path.Join(helperDir, versionFileName))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// EmbeddedIcon returns the application PNG icon bytes for XDG installation.
func EmbeddedIcon() []byte {
	return embeddedIconPNG
}

const (
	// helperName is the file name of the helper beside the installed launcher.
	helperName = "spacewave-helper"
	// versionFileName is the sibling version stamp read by Electron update checks.
	versionFileName = "version"
	// processExitTimeout bounds the wait for the desktop process to exit during update.
	processExitTimeout = 30 * time.Second
)

// Installer places the desktop launcher in the current user's XDG data directory.
type Installer struct {
	// dir is the install directory ($XDG_DATA_HOME/spacewave).
	dir string
	// launcher is the installed launcher binary path.
	launcher string
	// versionFile is the sibling version stamp path.
	versionFile string
	// desktopEntry is the XDG applications .desktop path.
	desktopEntry string
	// iconPath is the XDG hicolor PNG icon path.
	iconPath string
}

// NewInstaller resolves the per-user XDG install locations.
func NewInstaller() (*Installer, error) {
	// Respect XDG_DATA_HOME when set, falling back to ~/.local/share.
	dataHome := strings.TrimSpace(os.Getenv("XDG_DATA_HOME"))
	if dataHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, errors.Wrap(err, "resolve user home directory")
		}
		dataHome = filepath.Join(home, ".local", "share")
	}

	return NewInstallerWithDataHome(dataHome), nil
}

// NewInstallerWithDataHome builds an Installer rooted at dataHome.
func NewInstallerWithDataHome(dataHome string) *Installer {
	dir := filepath.Join(dataHome, "spacewave")
	return &Installer{
		dir:          dir,
		launcher:     filepath.Join(dir, "spacewave"),
		versionFile:  filepath.Join(dir, versionFileName),
		desktopEntry: filepath.Join(dataHome, "applications", AppID+".desktop"),
		iconPath:     filepath.Join(dataHome, "icons", "hicolor", "512x512", "apps", AppID+".png"),
	}
}

// Dir returns the install directory.
func (i *Installer) Dir() string {
	return i.dir
}

// Launcher returns the installed launcher path.
func (i *Installer) Launcher() string {
	return i.launcher
}

// DesktopEntry returns the XDG desktop entry file path.
func (i *Installer) DesktopEntry() string {
	return i.desktopEntry
}

// IconPath returns the XDG hicolor icon file path.
func (i *Installer) IconPath() string {
	return i.iconPath
}

// VersionFile returns the sibling version file path.
func (i *Installer) VersionFile() string {
	return i.versionFile
}

// Installed reports whether a complete install is present.
func (i *Installer) Installed() bool {
	info, err := os.Stat(i.launcher)
	return err == nil && info.Mode().IsRegular()
}

// Runs reports whether executable is the installed launcher.
func (i *Installer) Runs(executable string) bool {
	// Resolve symlinks when possible so /proc/self/exe matches cleanly.
	resolvedExec := filepath.Clean(executable)
	if eval, err := filepath.EvalSymlinks(resolvedExec); err == nil {
		resolvedExec = eval
	}
	resolvedLauncher := i.launcher
	if eval, err := filepath.EvalSymlinks(resolvedLauncher); err == nil {
		resolvedLauncher = eval
	}
	return resolvedExec == resolvedLauncher
}

// InstallHelper publishes helper beside the launcher, keeping an existing helper.
func (i *Installer) InstallHelper(helper []byte) error {
	// Ensure the install directory exists before staging the helper.
	if err := os.MkdirAll(i.dir, 0o700); err != nil {
		return errors.Wrap(err, "create install directory")
	}
	return publishLinux(filepath.Join(i.dir, helperName), bytes.NewReader(helper), 0o755)
}

// InstallLauncher writes the XDG icon, desktop entry, and version stamp, then
// publishes source as the launcher. Call InstallHelper first.
func (i *Installer) InstallLauncher(source, version string) error {
	// Register icon, desktop entry, and version before the launcher marks install complete.
	if err := i.writeDesktopIntegration(version); err != nil {
		return err
	}

	// Publish the launcher from the running executable.
	input, err := os.Open(source)
	if err != nil {
		return errors.Wrap(err, "open launcher source")
	}
	defer input.Close()
	return publishLinux(i.launcher, input, 0o755)
}

// Start launches the installed binary detached from this process.
func (i *Installer) Start() error {
	// #nosec G204 -- launches the installed Spacewave binary under XDG_DATA_HOME.
	cmd := exec.Command(i.launcher)
	if err := cmd.Start(); err != nil {
		return errors.Wrap(err, "start installed Spacewave")
	}
	return cmd.Process.Release()
}

// Update replaces the installed helper, desktop integration, version stamp, and
// launcher once process pid has exited, then relaunches the installed binary.
func (i *Installer) Update(source, version string, helper []byte, pid int) error {
	// Wait for the desktop process to exit before relaunching its replacement.
	if err := waitForExitLinux(pid, processExitTimeout); err != nil {
		return err
	}

	// Atomically replace the helper and XDG metadata.
	if err := os.MkdirAll(i.dir, 0o700); err != nil {
		return errors.Wrap(err, "create install directory")
	}
	if err := replaceLinux(filepath.Join(i.dir, helperName), bytes.NewReader(helper), 0o755); err != nil {
		return err
	}
	if err := i.writeDesktopIntegration(version); err != nil {
		return err
	}

	// Atomically replace the launcher binary and start it.
	input, err := os.Open(source)
	if err != nil {
		return errors.Wrap(err, "open launcher source")
	}
	defer input.Close()
	if err := replaceLinux(i.launcher, input, 0o755); err != nil {
		return err
	}
	return i.Start()
}

// Uninstall removes the XDG desktop entry, icon, install directory, and
// optionally stateRoot when deleteData is set.
func (i *Installer) Uninstall(stateRoot string, deleteData bool) error {
	// Remove XDG desktop entry and icon first.
	if err := os.Remove(i.desktopEntry); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.Wrap(err, "remove desktop entry")
	}
	if err := os.Remove(i.iconPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.Wrap(err, "remove desktop icon")
	}

	// Remove the install directory; POSIX unlinks open executables cleanly.
	if err := os.RemoveAll(i.dir); err != nil {
		return errors.Wrap(err, "remove install directory")
	}

	// Remove saved local Spaces only when explicitly requested.
	if deleteData && stateRoot != "" {
		if err := os.RemoveAll(stateRoot); err != nil {
			return errors.Wrap(err, "remove state directory")
		}
	}
	return nil
}

// writeDesktopIntegration writes the XDG icon, desktop entry, and version file.
func (i *Installer) writeDesktopIntegration(version string) error {
	// Write the application icon into XDG hicolor.
	if icon := EmbeddedIcon(); len(icon) > 0 {
		if err := os.MkdirAll(filepath.Dir(i.iconPath), 0o755); err != nil {
			return errors.Wrap(err, "create icon directory")
		}
		if err := replaceLinux(i.iconPath, bytes.NewReader(icon), 0o644); err != nil {
			return err
		}
	}

	// Write the XDG desktop entry using the canonical reverse-DNS identity.
	if err := os.MkdirAll(filepath.Dir(i.desktopEntry), 0o755); err != nil {
		return errors.Wrap(err, "create applications directory")
	}
	entry := renderDesktopEntry(i.launcher)
	if err := replaceLinux(i.desktopEntry, strings.NewReader(entry), 0o644); err != nil {
		return err
	}

	// Write the sibling version stamp when a release version is known.
	if trimmed := strings.TrimSpace(version); trimmed != "" {
		if err := os.MkdirAll(i.dir, 0o700); err != nil {
			return errors.Wrap(err, "create install directory")
		}
		if err := replaceLinux(i.versionFile, strings.NewReader(trimmed+"\n"), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// desktopExecEscaper escapes a path for a quoted argument of an Exec key. A
// quoted argument escapes each of these characters with a backslash, the key's
// string value escapes that backslash again, and a literal percent sign is
// doubled because Exec reads one as a field code.
var desktopExecEscaper = strings.NewReplacer(
	`\`, `\\\\`,
	`"`, `\\"`,
	"`", "\\\\`",
	`$`, `\\$`,
	`%`, `%%`,
)

// renderDesktopEntry formats the XDG .desktop entry pointing at launcherPath.
func renderDesktopEntry(launcherPath string) string {
	escaped := desktopExecEscaper.Replace(launcherPath)
	return fmt.Sprintf(`[Desktop Entry]
Type=Application
Version=1.5
Name=Spacewave
Comment=Local-first collaborative workspaces
Exec="%s" %%U
Icon=%s
Terminal=false
Categories=Network;Utility;
StartupNotify=true
StartupWMClass=%s
Keywords=spacewave;files;drive;sync;collaborative;
Actions=uninstall;

[Desktop Action uninstall]
Name=Uninstall Spacewave
Exec="%s" uninstall
`, escaped, AppID, AppID, escaped)
}

// publishLinux stages src beside path and links it into place only when path is free.
func publishLinux(path string, src io.Reader, mode os.FileMode) (retErr error) {
	// Stage the contents with final permissions, removing the temp name afterward.
	staged, err := stageLinux(path, src, mode)
	if err != nil {
		return err
	}
	defer func() {
		if err := os.Remove(staged); err != nil && retErr == nil {
			retErr = errors.Wrap(err, "remove temporary install file")
		}
	}()

	// Hard-link publishes atomically without clobbering a concurrent launch.
	if err := os.Link(staged, path); err != nil && !errors.Is(err, os.ErrExist) {
		return errors.Wrapf(err, "publish %s", filepath.Base(path))
	}
	return nil
}

// replaceLinux stages src beside path and atomically renames it over path.
func replaceLinux(path string, src io.Reader, mode os.FileMode) error {
	// Write and fsync the temporary file in the destination directory.
	staged, err := stageLinux(path, src, mode)
	if err != nil {
		return err
	}

	// POSIX rename atomically swaps even open executables on the same filesystem.
	if err := os.Rename(staged, path); err != nil {
		_ = os.Remove(staged)
		return errors.Wrapf(err, "replace %s", filepath.Base(path))
	}
	return nil
}

// stageLinux writes src to a durable temporary file beside path with mode.
func stageLinux(path string, src io.Reader, mode os.FileMode) (string, error) {
	// Create a private temporary file in the destination directory.
	output, err := os.CreateTemp(filepath.Dir(path), ".install-*")
	if err != nil {
		return "", errors.Wrap(err, "create temporary install file")
	}
	if _, err := io.Copy(output, src); err != nil {
		_ = output.Close()
		_ = os.Remove(output.Name())
		return "", errors.Wrapf(err, "write %s", filepath.Base(path))
	}

	// Set permissions and fsync before making the file visible.
	if err := output.Chmod(mode); err != nil {
		_ = output.Close()
		_ = os.Remove(output.Name())
		return "", errors.Wrapf(err, "chmod %s", filepath.Base(path))
	}
	if err := output.Sync(); err != nil {
		_ = output.Close()
		_ = os.Remove(output.Name())
		return "", errors.Wrapf(err, "sync %s", filepath.Base(path))
	}
	if err := output.Close(); err != nil {
		_ = os.Remove(output.Name())
		return "", errors.Wrapf(err, "close %s", filepath.Base(path))
	}
	return output.Name(), nil
}

// waitForExitLinux waits up to timeout for process pid to exit.
func waitForExitLinux(pid int, timeout time.Duration) error {
	if pid <= 0 {
		return nil
	}
	deadline := time.Now().Add(timeout)
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("the desktop is still running")
		}
		//gostyle:timer external
		time.Sleep(50 * time.Millisecond)
	}
}
