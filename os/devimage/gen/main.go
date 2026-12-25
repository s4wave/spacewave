// Command gen writes the lock of the Spacewave OS development image. It picks the
// Debian packages with the resolver of os/sources/debian, which checks Debian's
// signature, and takes each toolchain's digest from its publisher. Edit the
// versions below and run it from the repository root to update the image:
//
//	go run ./os/devimage/gen
//
// It needs gpgv and Debian's archive keyring.
package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	os_devimage "github.com/s4wave/spacewave/os/devimage"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_sources_debian "github.com/s4wave/spacewave/os/sources/debian"
)

// The versions of the image.
const (
	debianSnapshot = "20261223T000000Z"
	goVersion      = "1.27.5"
	nodeVersion    = "25.9.0"
	bunVersion     = "1.5.0"
	rustVersion    = "1.101.0"
)

const (
	// debianSuite is the Debian release the packages come from.
	debianSuite = "trixie"
	// packagesIndex is the package index to resolve in.
	packagesIndex = "main/binary-amd64/Packages.gz"
	// layoutPackage creates the directories and links the others unpack over.
	layoutPackage = "base-files"
	// maxMetadataBytes bounds each index and digest file.
	maxMetadataBytes = 256 << 20
)

// debianPackages are the packages the image asks for. The resolver adds what they
// depend on.
var debianPackages = []string{
	// A base system.
	"base-files", "base-passwd", "bash", "coreutils", "dash", "debianutils", "diffutils", "findutils",
	"grep", "gzip", "hostname", "libc-bin", "mawk", "mount", "ncurses-base", "ncurses-bin", "netbase", "procps",
	"sed", "tar", "tzdata", "util-linux",
	// Tools developers and agents run.
	"bzip2", "ca-certificates", "curl", "file", "git", "jq", "less", "openssh-client", "patch", "python3",
	"ripgrep", "rsync", "unzip", "xz-utils", "zstd",
	// A C toolchain for cgo and Rust, and Clang for Blood.
	"clang", "g++", "gcc", "libc6-dev", "lld", "make", "pkgconf",
}

// rustComponents are the parts of the Rust release the image holds.
var rustComponents = []string{"rustc", "cargo", "rust-std", "clippy-preview", "rustfmt-preview"}

// main runs the command.
func main() {
	// Run it, and report a failure.
	var keyring, out string
	app := cli.NewApp()
	app.Name = "gen"
	app.Usage = "write the lock of the development image"
	app.Flags = []cli.Flag{
		&cli.StringFlag{Name: "keyring", Usage: "Debian archive keyring", Value: "/usr/share/keyrings/debian-archive-keyring.gpg", Destination: &keyring},
		&cli.StringFlag{Name: "out", Usage: "lock file to write", Value: "os/devimage/lock-amd64.json", Destination: &out},
	}
	app.Action = func(c *cli.Context) error { return run(c.Context, keyring, out) }
	if err := app.RunContext(context.Background(), os.Args); err != nil {
		_, _ = os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(1)
	}
}

// run resolves every artifact and writes the lock to out.
func run(ctx context.Context, keyringPath, out string) error {
	// Resolve the packages first, since they lay out the image.
	keyring, err := os.ReadFile(keyringPath) //nolint:gosec // the operator's own path
	if err != nil {
		return err
	}
	lock := &os_devimage.Lock{Arch: "amd64", DebianSnapshot: debianSnapshot}
	lock.Artifacts, err = resolvePackages(ctx, keyring)
	if err != nil {
		return errors.Wrap(err, "debian")
	}

	// Add each toolchain.
	for _, resolve := range []func(context.Context) ([]*os_devimage.Artifact, error){resolveGo, resolveNode, resolveBun, resolveRust} {
		artifacts, err := resolve(ctx)
		if err != nil {
			return err
		}
		lock.Artifacts = append(lock.Artifacts, artifacts...)
	}
	if err := lock.Validate(); err != nil {
		return err
	}

	// Write the lock.
	data, err := formatLock(lock)
	if err != nil {
		return err
	}
	return os.WriteFile(out, data, 0o644) //nolint:gosec // a source file
}

// formatLock encodes the lock as JSON with one artifact on each line, so that an
// update reads well as a diff.
func formatLock(lock *os_devimage.Lock) ([]byte, error) {
	// Encode the other fields, and leave their object open.
	header, err := (&os_devimage.Lock{Arch: lock.GetArch(), DebianSnapshot: lock.GetDebianSnapshot()}).MarshalJSON()
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.Write(bytes.TrimSuffix(header, []byte("}")))
	out.WriteString(",\"artifacts\":[")

	// Append the artifacts.
	for i, artifact := range lock.GetArtifacts() {
		data, err := artifact.MarshalJSON()
		if err != nil {
			return nil, err
		}
		if i != 0 {
			out.WriteByte(',')
		}
		out.WriteByte('\n')
		out.Write(data)
	}
	out.WriteString("\n]}\n")
	return out.Bytes(), nil
}

// resolvePackages returns the requested packages and their dependencies.
func resolvePackages(ctx context.Context, keyring []byte) ([]*os_devimage.Artifact, error) {
	// Read the signed release and its package index.
	mirror := "https://snapshot.debian.org/archive/debian/" + debianSnapshot
	dist := mirror + "/dists/" + debianSuite
	release, err := get(ctx, dist+"/InRelease")
	if err != nil {
		return nil, err
	}
	index, err := get(ctx, dist+"/"+packagesIndex)
	if err != nil {
		return nil, err
	}

	// Verify and solve.
	plan, err := os_sources_debian.NewProvider().Resolve(ctx, &os_sources.ResolveRequest{
		EntryLevel:   os_sources.EntryLevelSpacewaveOS,
		Profile:      os_sources.DefaultQEMUX64Profile(os_sources.ProviderDebian, os_sources.ProviderSkiffOS),
		OwnedOutputs: []os_sources.OutputRole{os_sources.OutputRoleBaseRoot},
		Config: &os_sources_debian.ResolveConfig{
			Snapshot: os_sources.RepoSnapshotPin{
				Name: "debian-" + debianSuite, URI: mirror, Suite: debianSuite, Component: "main", Revision: debianSnapshot,
				Keyring: []os_sources.KeyringPin{{Format: "openpgp", KeyID: "debian-archive-keyring", PublicKey: keyring}},
			},
			InRelease:         release,
			PackagesIndexPath: packagesIndex,
			PackagesIndexRaw:  index,
			RequestedPackages: debianPackages,
		},
	})
	if err != nil {
		return nil, err
	}

	// Put the layout first and keep the resolver's order for the rest.
	var layout, rest []*os_devimage.Artifact
	for _, pkg := range plan.Packages {
		artifact := &os_devimage.Artifact{
			Name: pkg.Name, Version: pkg.Version, Url: mirror + "/" + pkg.Filename, Sha256: pkg.SHA256,
			Format: os_devimage.ArtifactFormat_ARTIFACT_FORMAT_DEB,
		}
		if pkg.Name == layoutPackage {
			layout = append(layout, artifact)
		} else {
			rest = append(rest, artifact)
		}
	}
	return append(layout, rest...), nil
}

// resolveGo returns the Go toolchain, unpacked at /usr/local/go.
func resolveGo(ctx context.Context) ([]*os_devimage.Artifact, error) {
	// Read the digest beside the archive.
	url := "https://dl.google.com/go/go" + goVersion + ".linux-amd64.tar.gz"
	sum, err := get(ctx, url+".sha256")
	if err != nil {
		return nil, err
	}
	return []*os_devimage.Artifact{{
		Name: "go", Version: goVersion, Url: url, Sha256: strings.TrimSpace(string(sum)),
		Format: os_devimage.ArtifactFormat_ARTIFACT_FORMAT_TAR_GZ, Prefix: "go", Target: "usr/local/go",
	}}, nil
}

// resolveNode returns Node.js and npm, unpacked in /usr/local.
func resolveNode(ctx context.Context) ([]*os_devimage.Artifact, error) {
	// Find the archive's digest in the release's list.
	dir := "node-v" + nodeVersion + "-linux-x64"
	base := "https://nodejs.org/dist/v" + nodeVersion + "/"
	sum, err := getSum(ctx, base+"SHASUMS256.txt", dir+".tar.gz")
	if err != nil {
		return nil, err
	}
	return []*os_devimage.Artifact{{
		Name: "node", Version: nodeVersion, Url: base + dir + ".tar.gz", Sha256: sum,
		Format: os_devimage.ArtifactFormat_ARTIFACT_FORMAT_TAR_GZ, Prefix: dir, Target: "usr/local",
	}}, nil
}

// resolveBun returns the Bun executable, in the build that needs no AVX2.
func resolveBun(ctx context.Context) ([]*os_devimage.Artifact, error) {
	// Find the archive's digest in the release's list.
	dir := "bun-linux-x64-baseline"
	base := "https://github.com/oven-sh/bun/releases/download/bun-v" + bunVersion + "/"
	sum, err := getSum(ctx, base+"SHASUMS256.txt", dir+".zip")
	if err != nil {
		return nil, err
	}
	return []*os_devimage.Artifact{{
		Name: "bun", Version: bunVersion, Url: base + dir + ".zip", Sha256: sum,
		Format: os_devimage.ArtifactFormat_ARTIFACT_FORMAT_ZIP, Prefix: dir, Target: "usr/local/bin",
	}}, nil
}

// resolveRust returns the Rust components, each unpacked in /usr/local.
func resolveRust(ctx context.Context) ([]*os_devimage.Artifact, error) {
	// Read the release's manifest.
	const target = "x86_64-unknown-linux-gnu"
	manifest, err := get(ctx, "https://static.rust-lang.org/dist/channel-rust-"+rustVersion+".toml")
	if err != nil {
		return nil, err
	}

	// Take each component's archive and digest from its section.
	artifacts := make([]*os_devimage.Artifact, 0, len(rustComponents))
	for _, component := range rustComponents {
		_, section, found := strings.Cut(string(manifest), "[pkg."+component+".target."+target+"]\n")
		if !found {
			return nil, errors.Errorf("rust manifest has no %s", component)
		}
		section, _, _ = strings.Cut(section, "\n[")
		fields := make(map[string]string)
		for line := range strings.Lines(section) {
			if key, value, ok := strings.Cut(strings.TrimSpace(line), " = "); ok {
				fields[key] = strings.Trim(value, "\"")
			}
		}

		// The archive holds one directory per component, named after it.
		dir := component
		if component == "rust-std" {
			dir += "-" + target
		}
		artifacts = append(artifacts, &os_devimage.Artifact{
			Name: component, Version: rustVersion, Url: fields["url"], Sha256: fields["hash"],
			Format: os_devimage.ArtifactFormat_ARTIFACT_FORMAT_TAR_GZ,
			Prefix: strings.TrimSuffix(path.Base(fields["url"]), ".tar.gz") + "/" + dir,
			Target: "usr/local",
		})
	}
	return artifacts, nil
}

// getSum returns the digest of the file name in the checksum list at url.
func getSum(ctx context.Context, url, name string) (string, error) {
	// Read the list, which has a digest and a name on each line.
	list, err := get(ctx, url)
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(list)) {
		if fields := strings.Fields(line); len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == name {
			return fields[0], nil
		}
	}
	return "", errors.Errorf("%s has no digest of %s", url, name)
}

// get returns the document at url.
func get(ctx context.Context, url string) ([]byte, error) {
	// Request it.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // the publishers above
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck
	if resp.StatusCode != http.StatusOK {
		return nil, errors.Errorf("GET %s: %s", url, resp.Status)
	}
	return os_sources.ReadBounded(io.Reader(resp.Body), maxMetadataBytes, url)
}
