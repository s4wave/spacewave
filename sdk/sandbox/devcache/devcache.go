// Package s4wave_sandbox_devcache gives the development sandboxes of a repository
// shared tool caches, and builds the Forge task that fills those caches over the
// network so that the sandboxes themselves can stay offline.
package s4wave_sandbox_devcache

import (
	"maps"
	"path"
	"slices"

	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// cacheDir is the directory in a sandbox that holds the cache volumes.
const cacheDir = "/cache"

// searchPath is the search path of a development sandbox, which starts with no
// environment of its own.
const searchPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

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
// The s4fs-ns backend mounts no /proc, and only a process in the sandbox can. Go
// and other tools do not start without one.
//
// Its arguments are the mounts of the Space, which it makes read-only before it
// runs a tool, so that a tool can write only to the caches and the ignored
// directories. The Worker cannot mount them read-only itself, because it first
// creates the mountpoints of the ignored directories inside them. This stops
// mistakes, not hostile code: a dependency that undoes it can do no more than it
// can in the session, which mounts the Workdir writable.
//
// It writes the name of each filled tool to $FILL_OUTPUT.
const fillScript = `
if [ ! -e /proc/self ]; then
	mount -t proc -o nosuid,nodev,noexec proc /proc
fi
for dir in "$@"; do
	mount -o remount,bind,ro "$dir"
done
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

// writableTrees returns the targets of the Space's trees that mounts lets a
// sandbox change.
func writableTrees(mounts []*forge_sandbox.Mount) []string {
	var targets []string
	for _, m := range mounts {
		if m.GetKind() == forge_sandbox.MountKind_MOUNT_KIND_UNIXFS && !m.GetReadOnly() {
			targets = append(targets, m.GetTarget())
		}
	}
	return targets
}

// FillSpec returns the spec of the sandbox that fills the caches of session, the
// spec of a repository's development sandbox. It keeps the session's root, Workdir
// and caches, so the fill writes exactly the directories the session reads. It
// reads the Workdir but does not change it, so a repository whose tools install
// into the Workdir must ignore that directory, as AddMounts describes. It reaches
// only FillHosts.
//
// Dependencies may run code while they install, so the fill leaves out everything
// of the session that has no part in it: host directories, the Git
// directory, attachments, devices and the checkpoint.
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

	// Keep the root, the mounts a fill needs, and the resources.
	spec := session.CloneVT()
	spec.Mounts = slices.DeleteFunc(spec.Mounts, func(m *forge_sandbox.Mount) bool {
		return !isFillMount(m.GetKind())
	})
	spec.Attachments = nil
	spec.Capabilities = nil
	spec.CheckpointBase = ""

	// Run the fill with access to the registries.
	spec.NetworkMode = forge_sandbox.NetworkMode_NETWORK_MODE_ALLOWLIST
	spec.NetworkAllowlist = slices.Clone(FillHosts)
	spec.Entrypoint = []string{"/bin/sh", "-ec"}
	spec.Args = append([]string{fillScript, "cache-fill"}, writableTrees(spec.GetMounts())...)
	if spec.Env == nil {
		spec.Env = make(map[string]string)
	}
	spec.Env["FILL_OUTPUT"] = path.Join(outputDir, OutputName)
	return spec, spec.Validate()
}
