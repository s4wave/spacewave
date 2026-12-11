//go:build windows

package launcher_install

import (
	"path/filepath"
	"time"
	"unsafe"

	"github.com/pkg/errors"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// uninstallKey is the per-user registry key that lists Spacewave in
// Settings > Apps.
const uninstallKey = `Software\Microsoft\Windows\CurrentVersion\Uninstall\Spacewave`

// uninstallPublisher is the publisher Settings > Apps shows. It equals the
// signer name the release expects on the launcher's Authenticode signature
// (BLDR_WINDOWS_SIGN_PUBLISHER in scripts/release/build-helper.sh).
const uninstallPublisher = "Aperture Robotics, LLC."

// writeUninstallEntry lists the install in Settings > Apps, with an uninstall
// command that runs the launcher's uninstall subcommand. source is the
// executable being installed as launcher; its stamped version and size
// describe the install, so Settings > Apps and winget show the installed
// version after every install and update.
func writeUninstallEntry(dir, launcher, source string) error {
	// Create or open the per-user uninstall key.
	key, _, err := registry.CreateKey(registry.CURRENT_USER, uninstallKey, registry.SET_VALUE)
	if err != nil {
		return errors.Wrap(err, "create uninstall registry key")
	}
	defer key.Close()

	// Describe the app, its icon and its uninstall command.
	values := []struct {
		name, value string
	}{
		{"DisplayName", "Spacewave"},
		{"DisplayIcon", launcher + ",0"},
		{"Publisher", uninstallPublisher},
		{"URLInfoAbout", "https://spacewave.app"},
		{"InstallLocation", dir},
		{"InstallDate", time.Now().Format("20060102")},
		{"UninstallString", `"` + launcher + `" uninstall`},
	}
	for _, value := range values {
		if err := key.SetStringValue(value.name, value.value); err != nil {
			return errors.Wrapf(err, "write uninstall %s", value.name)
		}
	}

	// Name the installed version. A build without a stamped version, such as
	// a development build, removes the value an earlier release wrote.
	if version, ok := executableVersion(source); ok {
		if err := key.SetStringValue("DisplayVersion", version); err != nil {
			return errors.Wrap(err, "write uninstall DisplayVersion")
		}
	} else if err := key.DeleteValue("DisplayVersion"); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return errors.Wrap(err, "clear uninstall DisplayVersion")
	}

	// Report the install size in kilobytes and offer only removal, with no
	// modify or repair action.
	numbers := []struct {
		name  string
		value uint32
	}{
		{"EstimatedSize", installSizeKB(source, filepath.Join(dir, helperName))},
		{"NoModify", 1},
		{"NoRepair", 1},
	}
	for _, number := range numbers {
		if err := key.SetDWordValue(number.name, number.value); err != nil {
			return errors.Wrapf(err, "write uninstall %s", number.name)
		}
	}
	return nil
}

// executableVersion returns the product version stamped into the version
// resource of the executable at path, such as "0.57.32". It reports false for
// an executable that carries no version.
func executableVersion(path string) (string, bool) {
	// Read the executable's version resource.
	size, err := windows.GetFileVersionInfoSize(path, nil)
	if err != nil || size == 0 {
		return "", false
	}
	block := make([]byte, size)
	if err := windows.GetFileVersionInfo(path, 0, size, unsafe.Pointer(&block[0])); err != nil {
		return "", false
	}

	// Locate the fixed version numbers inside the resource.
	var fixed *windows.VS_FIXEDFILEINFO
	var fixedLen uint32
	if err := windows.VerQueryValue(unsafe.Pointer(&block[0]), `\`, unsafe.Pointer(&fixed), &fixedLen); err != nil {
		return "", false
	}
	if fixed == nil || fixedLen < uint32(unsafe.Sizeof(*fixed)) {
		return "", false
	}

	// Format the product version as the release wrote it.
	return formatProductVersion(fixed.ProductVersionMS, fixed.ProductVersionLS)
}
