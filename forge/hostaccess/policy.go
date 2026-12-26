// Package forge_hostaccess holds a Forge Worker operator's choice of the host
// programs, paths, devices and networks that jobs may use.
//
// A job's spec comes from its Space, so it may only ask for host access. The
// Worker process's environment grants it, and grants nothing by default.
package forge_hostaccess

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/pkg/errors"
)

const (
	// EnvDockerPath names the Docker CLI the Worker runs, such as
	// /usr/bin/podman. It defaults to docker.
	EnvDockerPath = "SPACEWAVE_FORGE_DOCKER_PATH"
	// EnvReadPaths lists the host paths a job may read, separated as in PATH.
	// The path / also lets a bwrap job run on the host's root filesystem. A job
	// may clone a Git repository from the host only when its path is listed.
	EnvReadPaths = "SPACEWAVE_FORGE_READ_PATHS"
	// EnvWritePaths lists the host paths a job may read and write, separated as
	// in PATH.
	EnvWritePaths = "SPACEWAVE_FORGE_WRITE_PATHS"
	// EnvDevices lists the host device nodes a job may use, separated as in
	// PATH. A KVM desktop uses the render node /dev/dri/renderD128 only when it
	// is listed. /dev/kvm needs no entry for a KVM sandbox, since the operator
	// approves that backend.
	EnvDevices = "SPACEWAVE_FORGE_DEVICES"
	// EnvBuildDirs lists the source checkouts a job may build directly on the
	// host, separated as in PATH. Such a build runs the job's source as the
	// Worker's user, outside any sandbox.
	EnvBuildDirs = "SPACEWAVE_FORGE_BUILD_DIRS"
	// EnvNetworks lists the Docker networks a job may join besides none and the
	// default bridge, such as host, separated by commas. A sandbox with internet
	// access also needs host, since it reaches the host's loopback services.
	EnvNetworks = "SPACEWAVE_FORGE_NETWORKS"
)

// ErrDenied is returned for host access the Worker's operator has not granted.
var ErrDenied = errors.New("host access is not granted by this Worker")

// dockerEnvKeys are the environment variables that select and reach the
// Docker daemon, which the Worker passes from its own environment to the CLI.
var dockerEnvKeys = []string{
	"PATH", "HOME", "XDG_RUNTIME_DIR", "DOCKER_HOST", "DOCKER_CONTEXT",
	"DOCKER_CONFIG", "DOCKER_CERT_PATH", "DOCKER_TLS_VERIFY",
}

// Policy is the host access one Worker grants the jobs it runs. A nil Policy
// grants none.
type Policy struct {
	// DockerPath is the Docker CLI the Worker runs, docker when empty.
	DockerPath string
	// DockerEnv is the environment the Worker gives the Docker CLI.
	DockerEnv map[string]string
	// ReadPaths are the host paths a job may read.
	ReadPaths []string
	// WritePaths are the host paths a job may read and write.
	WritePaths []string
	// Devices are the host device nodes a job may use.
	Devices []string
	// BuildDirs are the source checkouts a job may build directly on the host.
	BuildDirs []string
	// Networks are the Docker networks a job may join besides none and the
	// default bridge.
	Networks []string
}

// FromEnv returns the Policy the Worker process's environment grants.
func FromEnv() *Policy {
	// Read the operator's lists.
	p := &Policy{
		DockerPath: strings.TrimSpace(os.Getenv(EnvDockerPath)),
		DockerEnv:  make(map[string]string, len(dockerEnvKeys)),
		ReadPaths:  pathsFromEnv(EnvReadPaths),
		WritePaths: filterSafeWritePaths(pathsFromEnv(EnvWritePaths)),
		Devices:    pathsFromEnv(EnvDevices),
		BuildDirs:  pathsFromEnv(EnvBuildDirs),
	}
	for network := range strings.SplitSeq(os.Getenv(EnvNetworks), ",") {
		if network = strings.TrimSpace(network); network != "" {
			p.Networks = append(p.Networks, network)
		}
	}

	// Pass on the variables that reach the operator's Docker daemon.
	for _, key := range dockerEnvKeys {
		if val, ok := os.LookupEnv(key); ok {
			p.DockerEnv[key] = val
		}
	}
	return p
}

// pathsFromEnv returns the cleaned absolute paths listed in variable key.
func pathsFromEnv(key string) []string {
	var paths []string
	for _, path := range filepath.SplitList(os.Getenv(key)) {
		if filepath.IsAbs(path) {
			paths = append(paths, filepath.Clean(path))
		}
	}
	return paths
}

// GetDockerPath returns the Docker CLI the Worker runs.
func (p *Policy) GetDockerPath() string {
	if p == nil || p.DockerPath == "" {
		return "docker"
	}
	return p.DockerPath
}

// GetDockerEnv returns the environment the Worker gives the Docker CLI.
func (p *Policy) GetDockerEnv() map[string]string {
	if p == nil {
		return nil
	}
	return p.DockerEnv
}

// CheckDockerCLI refuses a Docker CLI path or environment value that differs
// from the Worker's own. An empty path and an absent variable ask for nothing.
func (p *Policy) CheckDockerCLI(path string, env map[string]string) error {
	if path != "" && path != p.GetDockerPath() {
		return errors.Wrapf(ErrDenied, "docker_path %q (set %s)", path, EnvDockerPath)
	}
	for key, val := range env {
		if own, ok := p.GetDockerEnv()[key]; !ok || own != val {
			return errors.Wrapf(ErrDenied, "docker_env %s (set it in the Worker's environment)", key)
		}
	}
	return nil
}

// maxLinks is the most links linkSteps follows in one path, as Linux does.
const maxLinks = 40

// checkNested refuses a listed path that is reached through a place strictly
// below a directory that jobs may write, where a job could have put a link to
// another path. It follows the links in both paths. A build writes its
// checkout, so a build directory counts as one.
func (p *Policy) checkNested(path string) error {
	steps := linkSteps(path)
	for _, dir := range slices.Concat(p.WritePaths, p.BuildDirs) {
		target := linkEnd(dir)
		for _, step := range steps {
			if isBelow(step, dir) || isBelow(step, target) {
				return errors.Wrapf(ErrDenied, "host path %q leads below %q, which jobs may write", path, dir)
			}
		}
	}
	return nil
}

// isBelow reports whether path is strictly below dir.
func isBelow(path, dir string) bool {
	sep := string(filepath.Separator)
	return path != dir && strings.HasPrefix(path, strings.TrimSuffix(dir, sep)+sep)
}

// linkSteps returns path as spelled and every place the system passes through
// to reach it, following links, with the place it ends last. Naming each step
// shows a link that itself lies in a writable directory, wherever it leads
// now. From the first place that can't be read, or beyond maxLinks links, the
// rest keeps its spelling.
func linkSteps(path string) []string {
	// Walk from the root, with the components still to pass in rest.
	sep := string(filepath.Separator)
	root := filepath.VolumeName(path) + sep
	split := func(p string) []string { return strings.Split(strings.TrimPrefix(p, filepath.VolumeName(p)), sep) }
	steps, cur, rest := []string{path}, root, split(path)
	for links := 0; len(rest) != 0; {
		// Pass one component. cur holds no links, so its parent is lexical.
		next := filepath.Join(cur, rest[0])
		rest = rest[1:]
		if next == cur {
			continue
		}
		steps = append(steps, next)
		info, err := os.Lstat(next)
		if err != nil || links == maxLinks {
			return append(steps, filepath.Join(append([]string{next}, rest...)...))
		}
		if info.Mode()&os.ModeSymlink == 0 {
			cur = next
			continue
		}

		// Continue at the link's target, from the root when it is absolute.
		target, err := os.Readlink(next)
		if err != nil {
			return append(steps, filepath.Join(append([]string{next}, rest...)...))
		}
		links++
		if filepath.IsAbs(target) {
			cur = root
		}
		rest = append(split(target), rest...)
	}
	return append(steps, cur)
}

// CheckRead refuses a host path the Worker does not let jobs read. The path
// must be spelled as the operator lists it: a path below a listed one could
// lead elsewhere through a link that a job made. For the same reason, a listed
// path that leads below one that jobs may write is refused.
func (p *Policy) CheckRead(path string) error {
	if p != nil && (slices.Contains(p.ReadPaths, path) || slices.Contains(p.WritePaths, path)) {
		return p.checkNested(path)
	}
	return errors.Wrapf(ErrDenied, "read host path %q (list it in %s)", path, EnvReadPaths)
}

// CheckReadRepository refuses a Git repository on the host that the Worker does
// not let jobs read, matched as CheckRead matches a path. Opening a repository
// follows its links and its alternates to other paths, so one that jobs may
// write any part of is refused.
func (p *Policy) CheckReadRepository(path string) error {
	// Match the path as the operator lists it for reading.
	if p == nil || !slices.Contains(p.ReadPaths, path) {
		return errors.Wrapf(ErrDenied, "read host repository %q (list it in %s)", path, EnvReadPaths)
	}

	// Refuse a repository that is, or holds, a directory that jobs may write,
	// as the operator spells both and where their links lead.
	end := linkEnd(path)
	for _, dir := range slices.Concat(p.WritePaths, p.BuildDirs) {
		dirEnd := linkEnd(dir)
		if dir == path || isBelow(dir, path) || dir == end || isBelow(dir, end) || dirEnd == end || isBelow(dirEnd, end) {
			return errors.Wrapf(ErrDenied, "host repository %q holds %q, which jobs may write", path, dir)
		}
	}
	return p.checkNested(path)
}

// linkEnd returns the place path leads to once its links are followed.
func linkEnd(path string) string {
	steps := linkSteps(path)
	return steps[len(steps)-1]
}

// filterSafeWritePaths drops any write path that is os.TempDir() or an
// ancestor of it, because Workers create job input and output directories under
// os.TempDir().
func filterSafeWritePaths(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if isTempDirOrAncestor(p) {
			continue
		}
		out = append(out, p)
	}
	return out
}

// foldPathCase is set where the system's usual filesystem ignores case, so a
// path can name a directory in another spelling.
const foldPathCase = runtime.GOOS == "darwin" || runtime.GOOS == "windows"

// isTempDirOrAncestor reports whether path equals os.TempDir() or is an
// ancestor of it (following symlinks on both).
func isTempDirOrAncestor(path string) bool {
	// Find the temp dir from the working directory if it is relative, as
	// creating a file in it does. Without one, no path is known to be safe.
	tmp, err := filepath.Abs(os.TempDir())
	if err != nil {
		return true
	}

	// Compare both as spelled and where their links lead.
	cleaned, tmpEnd := filepath.Clean(path), linkEnd(tmp)
	for _, dir := range []string{cleaned, linkEnd(cleaned)} {
		if holdsPath(dir, tmp, foldPathCase) || holdsPath(dir, tmpEnd, foldPathCase) {
			return true
		}
	}
	return false
}

// holdsPath reports whether path is dir or below it, comparing the components
// of both cleaned paths, without case if fold is set.
func holdsPath(dir, path string, fold bool) bool {
	// Split both, where a filesystem root has only its volume.
	sep := string(filepath.Separator)
	dirs, parts := strings.Split(strings.TrimSuffix(dir, sep), sep), strings.Split(path, sep)
	if len(dirs) > len(parts) {
		return false
	}

	// Match every component of dir.
	for i, name := range dirs {
		if name != parts[i] && (!fold || !strings.EqualFold(name, parts[i])) {
			return false
		}
	}
	return true
}

// CheckWrite refuses a host path the Worker does not let jobs write, matched
// as CheckRead matches it.
func (p *Policy) CheckWrite(path string) error {
	if isTempDirOrAncestor(path) {
		return errors.Wrapf(ErrDenied, "write host path %q contains temp dir %q", path, os.TempDir())
	}
	if p != nil && slices.Contains(p.WritePaths, path) {
		return p.checkNested(path)
	}
	return errors.Wrapf(ErrDenied, "write host path %q (list it in %s)", path, EnvWritePaths)
}

// CheckDevice refuses a host device node the Worker does not let jobs use,
// matched as CheckRead matches a path.
func (p *Policy) CheckDevice(device string) error {
	if p != nil && slices.Contains(p.Devices, device) {
		return p.checkNested(device)
	}
	return errors.Wrapf(ErrDenied, "host device %q (list it in %s)", device, EnvDevices)
}

// CheckBuildDir refuses to build on the host in a checkout the Worker does not
// list, matched as CheckRead matches it.
func (p *Policy) CheckBuildDir(dir string) error {
	if p != nil && slices.Contains(p.BuildDirs, dir) {
		return p.checkNested(dir)
	}
	return errors.Wrapf(ErrDenied, "build on the host in %q (list it in %s)", dir, EnvBuildDirs)
}

// CheckNetwork refuses a Docker network that is neither private to the
// container, Docker's default bridge, nor one the Worker lists.
func (p *Policy) CheckNetwork(network string) error {
	switch network {
	case "", "none", "bridge", "default":
		return nil
	}
	if p != nil && slices.Contains(p.Networks, network) {
		return nil
	}
	return errors.Wrapf(ErrDenied, "network %q (list it in %s)", network, EnvNetworks)
}
