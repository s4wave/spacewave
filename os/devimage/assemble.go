package os_devimage

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"
	"path"

	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
)

const (
	// ToolGuestBridge names the GuestBridge executable in the tools tree. It
	// serves the Sandbox's terminal and commands.
	ToolGuestBridge = "spacewave-guestbridge"
	// ToolGit names the Git wrapper in the tools tree. It takes the place of git,
	// and finds the real one at realGit.
	ToolGit = "spacewave-git"
	// ToolBlood names the directory of the Blood toolchain in the tools tree. It
	// holds the blood executable and its std-store directory.
	ToolBlood = "blood"
	// ToolBldr names the optional Bldr runner executable in the tools tree. When
	// present, it is installed at /usr/bin/bldr for sandboxed plugin builds.
	ToolBldr = "bldr"
	// ToolSDK names the optional carried TypeScript SDK directory in the tools
	// tree. When present, it is installed at /sdk with its module symlink.
	ToolSDK = "sdk"
)

const (
	// gitPath is where programs look for Git.
	gitPath = "usr/bin/git"
	// realGit is where the Git wrapper looks for the real Git.
	realGit = "usr/libexec/spacewave/git"
	// bloodDir is the directory of the Blood toolchain.
	bloodDir = "opt/blood"
	// bldrPath is where sandboxed plugin builds invoke the Bldr runner.
	bldrPath = "usr/bin/bldr"
	// sdkDir is where the carried TypeScript SDK lives inside the toolchain root.
	sdkDir = "sdk"
	// certificateDir is where Debian keeps each trusted certificate.
	certificateDir = "usr/share/ca-certificates"
	// maxCertificateBytes bounds the certificate bundle, which is built in memory.
	// Debian's is about 200 KB.
	maxCertificateBytes = 16 << 20
)

// osRelease identifies the image to programs that read os-release.
const osRelease = `PRETTY_NAME="Spacewave OS (development)"
NAME="Spacewave OS"
ID=spacewave
ID_LIKE=debian
HOME_URL="https://spacewave.app/"
`

// links are more names of installed programs, each a target relative to the link
// and the link: Go and Bun on the search path, and the names that Debian's
// alternatives system, which only maintainer scripts run, would choose.
var links = [][2]string{
	{"../go/bin/go", "usr/local/bin/go"},
	{"../go/bin/gofmt", "usr/local/bin/gofmt"},
	{"bun", "usr/local/bin/bunx"},
	{"gcc", "usr/bin/cc"},
	{"g++", "usr/bin/c++"},
	{"mawk", "usr/bin/awk"},
	{"which.debianutils", "usr/bin/which"},
}

// Assemble builds the image's root filesystem in the empty directory dir: it
// downloads and unpacks each artifact of lock, installs the tools and does the
// setup Debian leaves to maintainer scripts. It runs none of the files it
// installs. scratch holds one download at a time.
//
// It refuses a tools tree with a link where it expects a file or directory. tools
// must implement fs.ReadLinkFS to report links, as os.Root.FS does.
func Assemble(ctx context.Context, le *logrus.Entry, lock *Lock, fetch FetchFunc, tools fs.FS, dir, scratch string) error {
	// Confine every write to the directory.
	if err := lock.Validate(); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck
	image := newUnpacker(root)

	// Unpack the downloads in order.
	file, err := os.CreateTemp(scratch, "devimage-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name()) //nolint:errcheck
	defer file.Close()           //nolint:errcheck
	for _, a := range lock.GetArtifacts() {
		if err := download(ctx, fetch, a, file); err != nil {
			return err
		}
		info, err := file.Stat()
		if err != nil {
			return err
		}
		if err := image.unpack(a, file, info.Size()); err != nil {
			return errors.Wrapf(err, "unpack %s", a.GetName())
		}
		le.WithField("artifact", a.GetName()).WithField("version", a.GetVersion()).Debug("unpacked")
	}

	// Finish the image.
	if err := image.installTools(tools); err != nil {
		return errors.Wrap(err, "install tools")
	}
	return errors.Wrap(image.configure(), "configure image")
}

// installTools copies the tools tree into the image and puts the Git wrapper in
// Git's place. It copies only regular files and follows no link, since a link
// could name a file that is not part of the tree.
func (u *unpacker) installTools(tools fs.FS) error {
	// Move the real Git aside.
	if err := u.mkdir(path.Dir(realGit), 0o755); err != nil {
		return err
	}
	if err := u.root.Rename(gitPath, realGit); err != nil {
		return err
	}

	// Install the executables.
	for name, dest := range map[string]string{
		ToolGit:         gitPath,
		ToolGuestBridge: "usr/bin/spacewave-guestbridge",
	} {
		if err := u.copyTool(tools, name, dest, 0o755); err != nil {
			return err
		}
	}

	// Require a real directory of the Blood toolchain, since WalkDir follows a
	// link at its root.
	info, err := fs.Lstat(tools, ToolBlood)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.Errorf("%s is not a directory", ToolBlood)
	}

	// Install the toolchain, which finds its library beside its executable.
	err = fs.WalkDir(tools, ToolBlood, func(name string, entry fs.DirEntry, err error) error {
		// Create each directory.
		if err != nil {
			return err
		}
		dest := bloodDir + name[len(ToolBlood):]
		if entry.IsDir() {
			return u.mkdir(dest, 0o755)
		}

		// Copy the file, executable only if it is the compiler.
		mode := fs.FileMode(0o644)
		if name == path.Join(ToolBlood, "blood") {
			mode = 0o755
		}
		return u.copyTool(tools, name, dest, mode)
	})
	if err != nil {
		return err
	}

	// Put the compiler on the search path.
	if _, err := u.root.Stat(path.Join(bloodDir, "blood")); err != nil {
		return errors.Wrap(err, "blood executable")
	}
	if err := u.symlink("/"+bloodDir+"/blood", "usr/local/bin/blood"); err != nil {
		return err
	}

	// Install the optional Bldr runner and carried TypeScript SDK when supplied.
	if err := u.installOptionalBldr(tools); err != nil {
		return err
	}
	return u.installOptionalSDK(tools)
}

// installOptionalBldr installs ToolBldr at /usr/bin/bldr when present in tools.
func (u *unpacker) installOptionalBldr(tools fs.FS) error {
	// Skip cleanly when the tools tree does not ship a Bldr executable.
	if _, err := fs.Lstat(tools, ToolBldr); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	return u.copyTool(tools, ToolBldr, bldrPath, 0o755)
}

// installOptionalSDK copies the optional ToolSDK tree into /sdk without
// following symlinks and wires the carried spacewave module symlink.
func (u *unpacker) installOptionalSDK(tools fs.FS) error {
	// Require a real directory when ToolSDK is supplied.
	info, err := fs.Lstat(tools, ToolSDK)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if !info.IsDir() {
		return errors.Errorf("%s is not a directory", ToolSDK)
	}

	// Copy every regular file and directory from ToolSDK into /sdk.
	err = fs.WalkDir(tools, ToolSDK, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		dest := sdkDir + name[len(ToolSDK):]
		if entry.IsDir() {
			return u.mkdir(dest, 0o755)
		}
		return u.copyTool(tools, name, dest, 0o644)
	})
	if err != nil {
		return err
	}

	// Point the carried spacewave module path at /sdk unless already present.
	linkPath := path.Join(sdkDir, "vendor", "github.com", "s4wave", "spacewave")
	if _, err := u.root.Lstat(linkPath); err == nil {
		return nil
	}
	return u.symlink("/"+sdkDir, linkPath)
}

// copyTool writes the regular file name of tools as dest with mode, and refuses a
// link or any other kind of file.
func (u *unpacker) copyTool(tools fs.FS, name, dest string, mode fs.FileMode) error {
	// Look at the entry itself, not at what a link leads to.
	info, err := fs.Lstat(tools, name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.Errorf("%s is not a regular file", name)
	}
	return u.copyFile(tools, name, dest, mode)
}

// copyFile writes the file name of src as dest with mode.
func (u *unpacker) copyFile(src fs.FS, name, dest string, mode fs.FileMode) error {
	file, err := src.Open(name)
	if err != nil {
		return err
	}
	defer file.Close() //nolint:errcheck
	return errors.Wrap(u.writeFile(dest, mode, file), dest)
}

// configure writes the files that Debian's maintainer scripts would create.
func (u *unpacker) configure() error {
	// Link the programs, and check that each link finds one.
	for _, link := range links {
		if err := u.symlink(link[0], link[1]); err != nil {
			return errors.Wrap(err, link[1])
		}
		if _, err := u.root.Stat(link[1]); err != nil {
			return err
		}
	}

	// Create the account files and the certificate bundle.
	for name, source := range map[string]string{ //nolint:gosec // paths, not credentials
		"etc/passwd": "usr/share/base-passwd/passwd.master",
		"etc/group":  "usr/share/base-passwd/group.master",
	} {
		if err := u.copyFile(u.root.FS(), source, name, 0o644); err != nil {
			return err
		}
	}
	if err := u.bundleCertificates(); err != nil {
		return err
	}

	// Name the host and the image.
	if err := u.writeFile("etc/hosts", 0o644, bytes.NewReader([]byte("127.0.0.1 localhost\n::1 localhost\n"))); err != nil {
		return err
	}
	if err := u.root.Remove("usr/lib/os-release"); err != nil {
		return err
	}
	if err := u.writeFile("usr/lib/os-release", 0o644, bytes.NewReader([]byte(osRelease))); err != nil {
		return err
	}

	// Create the mountpoints a Sandbox and offline plugin builds use.
	for _, dir := range []string{
		"cache",
		"cache/go-build",
		"cache/go-mod",
		"cache/bun",
		"cache/bldr-web-pkgs",
		"dev",
		"out",
		"proc",
		"run",
		"run/spacewave",
		"sdk",
		"sys",
		"tmp",
		"work",
		"workspace",
	} {
		if err := u.mkdir(dir, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// bundleCertificates joins the trusted certificates into the one file TLS
// libraries read.
func (u *unpacker) bundleCertificates() error {
	// Collect them in the walk's fixed order.
	var bundle bytes.Buffer
	image := u.root.FS()
	err := fs.WalkDir(image, certificateDir, func(name string, entry fs.DirEntry, err error) error {
		// Open each certificate file.
		if err != nil || entry.IsDir() || path.Ext(name) != ".crt" {
			return err
		}
		file, err := image.Open(name)
		if err != nil {
			return err
		}
		defer file.Close() //nolint:errcheck

		// Append it, reading at most one byte past the limit.
		if _, err := io.Copy(&bundle, io.LimitReader(file, int64(maxCertificateBytes+1-bundle.Len()))); err != nil {
			return err
		}
		if bundle.Len() > maxCertificateBytes {
			return errors.Errorf("the trusted certificates are larger than %d bytes", maxCertificateBytes)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if bundle.Len() == 0 {
		return errors.New("the image has no trusted certificates")
	}
	return u.writeFile("etc/ssl/certs/ca-certificates.crt", 0o644, &bundle)
}
