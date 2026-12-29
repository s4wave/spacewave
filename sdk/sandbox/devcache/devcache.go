// Package s4wave_sandbox_devcache gives the development sandboxes of a repository
// shared tool caches, and builds the Forge task that fills those caches over the
// network so that the sandboxes themselves can stay offline.
package s4wave_sandbox_devcache

import (
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// cacheDir is the directory in a sandbox that holds the cache volumes.
const cacheDir = "/cache"

// searchPath is the search path of a development sandbox, which starts with no
// environment of its own.
const searchPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// DefaultFillTimeout bounds one cache-fill execution so a hung registry or
// install script cannot hold Worker capacity indefinitely.
const DefaultFillTimeout = 30 * time.Minute

// defaultFillStopTimeoutSeconds bounds graceful stop after timeout or cancel.
const defaultFillStopTimeoutSeconds uint32 = 30

// fillEntrypoint runs fillScript under timeout when the container has it,
// sending SIGKILL after 30 seconds if the workload ignores SIGTERM. Its arguments
// are the script, the script's name and the script's own arguments.
const fillEntrypoint = `
if [ -n "${FILL_TIMEOUT_SECONDS:-}" ] && command -v timeout >/dev/null 2>&1; then
	exec timeout -k 30 "$FILL_TIMEOUT_SECONDS" /bin/sh -ec "$@"
fi
exec /bin/sh -ec "$@"
`

// toolCache is one cache volume of a repository and the variable that points its
// tool there.
type toolCache struct {
	// volume names the volume and its directory below cacheDir.
	volume string
	// env is the environment variable naming the directory.
	env string
}

// toolCaches lists the volumes AddMounts mounts. Each tool locks or atomically
// replaces its own files, so concurrent sandboxes can share them.
var toolCaches = []toolCache{
	{volume: "go-build", env: "GOCACHE"},
	{volume: "go-mod", env: "GOMODCACHE"},
	{volume: "cargo-home", env: "CARGO_HOME"},
	{volume: "cargo-target", env: "CARGO_TARGET_DIR"},
	{volume: "bun", env: "BUN_INSTALL_CACHE_DIR"},
	// Blood keeps its packages, objects and standard library here.
	{volume: "xdg", env: "XDG_CACHE_HOME"},
}

// AddMounts mounts the Workdir object workdirKey at target in spec, starts the
// sandbox there, and mounts the tool caches of the repository repoKey. Each path
// in ignored, relative to the Workdir, becomes a directory kept on the Worker
// instead of in the Space, such as "node_modules".
//
// Every sandbox of the repository on one Worker shares the tool caches. The
// ignored directories belong to one Workdir.
func AddMounts(spec *forge_sandbox.SandboxSpec, repoKey, workdirKey, target string, ignored []string) error {
	// Mount the Workdir before the directories inside it.
	if repoKey == "" || workdirKey == "" {
		return errors.New("development caches need a repository and a Workdir")
	}
	spec.Workdir = target
	spec.Mounts = append(spec.Mounts, &forge_sandbox.Mount{
		Kind:   forge_sandbox.MountKind_MOUNT_KIND_UNIXFS,
		Source: workdirKey,
		Target: target,
	})
	for _, dir := range ignored {
		spec.Mounts = append(spec.Mounts, &forge_sandbox.Mount{
			Kind:   forge_sandbox.MountKind_MOUNT_KIND_CACHE,
			Target: path.Join(target, dir),
			Cache: &forge_sandbox.CacheMount{
				RepoObjectKey: repoKey,
				Directory: &forge_sandbox.CacheMount_Ignored{
					Ignored: &forge_sandbox.IgnoredDir{WorkdirObjectKey: workdirKey},
				},
			},
		})
	}

	// Give the tools a home and a search path unless spec sets its own.
	env := map[string]string{"HOME": "/root", "PATH": searchPath}
	maps.Copy(env, spec.GetEnv())

	// Mount the tool caches and name them to their tools.
	for _, cache := range toolCaches {
		dir := path.Join(cacheDir, cache.volume)
		env[cache.env] = dir
		spec.Mounts = append(spec.Mounts, &forge_sandbox.Mount{
			Kind:   forge_sandbox.MountKind_MOUNT_KIND_CACHE,
			Target: dir,
			Cache: &forge_sandbox.CacheMount{
				RepoObjectKey: repoKey,
				Directory: &forge_sandbox.CacheMount_Volume{
					Volume: &forge_sandbox.CacheVolume{Name: cache.volume},
				},
			},
		})
	}
	spec.Env = env
	return spec.Validate()
}

// FillHosts lists the public hosts a cache fill may reach: the Go module proxy
// and checksum database, the npm and crates.io registries, and GitHub, which
// serves Blood packages and toolchains and Git dependencies.
var FillHosts = []string{
	"proxy.golang.org",
	"sum.golang.org",
	"storage.googleapis.com",
	"registry.npmjs.org",
	"index.crates.io",
	"static.crates.io",
	"github.com",
	"codeload.github.com",
	"objects.githubusercontent.com",
	"release-assets.githubusercontent.com",
}

// fillScript downloads what the lock files in the Workdir name, then compiles the
// code once. A failed download fails the fill, since an offline sandbox could not
// recover from it. A failed build does not, because the Workdir may hold unfinished
// work: the fill reports it and keeps what did compile.
//
// The Worker mounts the Workdir read-only, so a tool can write only to the caches
// and the ignored directories. The script mounts nothing itself, since a sandbox
// has no right to.
//
// It writes the name of each filled tool to $FILL_OUTPUT.
const fillScript = `
filled=""
warm() {
	"$@" || echo "cache fill: '$*' failed; offline sandboxes will build the rest themselves" >&2
}
if [ -f go.mod ]; then
	go mod download
	filled="$filled go"
fi
if [ -f Cargo.lock ]; then
	cargo fetch --locked
	filled="$filled cargo"
fi
if [ -f bun.lock ] || [ -f bun.lockb ]; then
	bun install --frozen-lockfile || {
		[ -w node_modules ] || echo "cache fill: the Workdir is read-only; keep node_modules out of it with sandbox create --ignore node_modules" >&2
		exit 1
	}
	filled="$filled bun"
fi
if [ -f package.lock ]; then
	blood pkg fetch
fi
if [ -f package.blood ] || [ -f workspace.blood ]; then
	filled="$filled blood"
fi
if [ -f go.mod ]; then
	warm go build -o /dev/null ./...
fi
if [ -f Cargo.lock ]; then
	warm cargo build --offline --locked --workspace
fi
if [ -f package.blood ] || [ -f workspace.blood ]; then
	warm blood check
fi
echo "cache fill:${filled:- nothing to fill}"
echo "${filled# }" > "$FILL_OUTPUT"
`

// isFillMount reports whether a fill keeps the mounts of kind. It lists the kinds
// to keep, so that a fill with network access never sees a kind it does not know.
// MOUNT_KIND_UNKNOWN is not among them, since a backend binds its source from the
// host.
func isFillMount(kind forge_sandbox.MountKind) bool {
	switch kind {
	case forge_sandbox.MountKind_MOUNT_KIND_UNIXFS,
		forge_sandbox.MountKind_MOUNT_KIND_CACHE,
		forge_sandbox.MountKind_MOUNT_KIND_TMPFS:
		return true
	default:
		return false
	}
}

// workdirTree returns the target of the innermost UnixFS mount that holds the
// working directory of spec, or "" without one.
func workdirTree(spec *forge_sandbox.SandboxSpec) string {
	// Compare whole path components, so that /work does not hold /workshop.
	workdir := path.Clean(spec.GetWorkdir()) + "/"
	var tree string
	for _, m := range spec.GetMounts() {
		target := path.Clean(m.GetTarget())
		if m.GetKind() == forge_sandbox.MountKind_MOUNT_KIND_UNIXFS && strings.HasPrefix(workdir, target+"/") && len(target) > len(tree) {
			tree = target
		}
	}
	return tree
}

// FillSpec returns the spec of the sandbox that fills the caches of session, the
// spec of a repository's development sandbox. It keeps the session's root, Workdir
// and caches, so the fill writes exactly the directories the session reads. It
// reads the Workdir but does not change it, so a repository whose tools install
// into the Workdir must ignore that directory, as AddMounts describes. It reaches
// only FillHosts.
//
// Dependencies may run code while they install, so the fill leaves out everything
// of the session that has no part in it: its other environment variables and Space
// trees, host directories, the Git directory, attachments, devices and the
// checkpoint.
func FillSpec(session *forge_sandbox.SandboxSpec) (*forge_sandbox.SandboxSpec, error) {
	// Require caches to fill and a directory to read lock files in.
	if err := session.Validate(); err != nil {
		return nil, err
	}
	isCache := func(m *forge_sandbox.Mount) bool {
		return m.GetKind() == forge_sandbox.MountKind_MOUNT_KIND_CACHE
	}
	if !slices.ContainsFunc(session.GetMounts(), isCache) {
		return nil, errors.New("the sandbox has no cache mounts to fill")
	}
	if session.GetWorkdir() == "" {
		return nil, errors.New("the sandbox has no working directory to read lock files in")
	}

	// Keep only the root, the Workdir, the cache and tmpfs mounts, and the
	// resources. A fill runs the install scripts of dependencies, which must not
	// change the Workdir, or read or change the other trees of the Space.
	workdir := workdirTree(session)
	spec := session.CloneVT()
	spec.Mounts = slices.DeleteFunc(spec.Mounts, func(m *forge_sandbox.Mount) bool {
		if m.GetKind() == forge_sandbox.MountKind_MOUNT_KIND_UNIXFS {
			return path.Clean(m.GetTarget()) != workdir
		}
		return !isFillMount(m.GetKind())
	})
	for _, m := range spec.Mounts {
		switch m.GetKind() {
		case forge_sandbox.MountKind_MOUNT_KIND_UNIXFS:
			m.ReadOnly = true
		case forge_sandbox.MountKind_MOUNT_KIND_CACHE:
			// Cache fills populate host volumes even when sessions mount them read-only CoW.
			m.ReadOnly = false
		}
	}
	spec.Attachments = nil
	spec.Capabilities = nil
	spec.CheckpointBase = ""

	// Build a minimal allowlisted environment so session secrets and proxy
	// overrides never enter the network-enabled cache-fill sandbox.
	sessionEnv := session.GetEnv()
	env := map[string]string{
		"HOME":                 "/root",
		"PATH":                 searchPath,
		"FILL_OUTPUT":          path.Join(outputDir, OutputName),
		"FILL_TIMEOUT_SECONDS": strconv.Itoa(int(DefaultFillTimeout / time.Second)),
	}
	if home := sessionEnv["HOME"]; home != "" {
		env["HOME"] = home
	}
	if p := sessionEnv["PATH"]; p != "" {
		env["PATH"] = p
	}
	for _, cache := range toolCaches {
		if dir := sessionEnv[cache.env]; dir != "" {
			env[cache.env] = dir
		}
	}
	for _, cache := range pluginBuildCaches {
		if dir := sessionEnv[cache.env]; dir != "" {
			env[cache.env] = dir
		}
	}
	spec.Env = env

	// Run the fill with access to the registries and a bounded execution timeout.
	spec.NetworkMode = forge_sandbox.NetworkMode_NETWORK_MODE_ALLOWLIST
	spec.NetworkAllowlist = slices.Clone(FillHosts)
	spec.Entrypoint = []string{"/bin/sh", "-ec"}
	spec.Args = []string{fillEntrypoint, "cache-fill", fillScript, "cache-fill"}
	if spec.StopTimeoutSeconds == 0 {
		spec.StopTimeoutSeconds = defaultFillStopTimeoutSeconds
	}
	return spec, spec.Validate()
}
