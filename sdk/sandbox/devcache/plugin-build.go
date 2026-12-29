package s4wave_sandbox_devcache

import (
	"maps"
	"path"

	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

const (
	// PluginBuildGoBuildVolume is the devcache volume name holding GOCACHE.
	PluginBuildGoBuildVolume = "go-build"
	// PluginBuildGoModVolume is the devcache volume name holding GOMODCACHE.
	PluginBuildGoModVolume = "go-mod"
	// PluginBuildBunVolume is the devcache volume name holding BUN_INSTALL_CACHE_DIR.
	PluginBuildBunVolume = "bun"
	// PluginBuildBldrWebPkgsVolume is the devcache volume name holding BLDR_SHARED_INSTALL_CACHE.
	PluginBuildBldrWebPkgsVolume = "bldr-web-pkgs"
)

// pluginBuildCaches lists the read-only copy-on-write cache volumes mounted
// for offline plugin builds and the environment variables that point Go, Bun,
// and Bldr at them.
var pluginBuildCaches = []toolCache{
	{volume: PluginBuildGoBuildVolume, env: "GOCACHE"},
	{volume: PluginBuildGoModVolume, env: "GOMODCACHE"},
	{volume: PluginBuildBunVolume, env: "BUN_INSTALL_CACHE_DIR"},
	{volume: PluginBuildBldrWebPkgsVolume, env: "BLDR_SHARED_INSTALL_CACHE"},
}

// AddPluginBuildMounts attaches read-only copy-on-write MOUNT_KIND_CACHE
// volumes for Go, Bun, and Bldr shared web package caches to spec and sets
// GOCACHE, GOMODCACHE, BUN_INSTALL_CACHE_DIR, and BLDR_SHARED_INSTALL_CACHE.
// Every cache mount sets ReadOnly so s4fs-ns layers an ephemeral copy-on-write
// overlay over the host cache volume and discards in-sandbox mutations on exit.
func AddPluginBuildMounts(spec *forge_sandbox.SandboxSpec, repoKey string) error {
	// Require a valid spec and repository object key to scope the cache volumes.
	if spec == nil {
		return errors.New("plugin build caches need a sandbox spec")
	}
	if repoKey == "" {
		return errors.New("plugin build caches need a repository object key")
	}

	// Copy existing environment entries so operator overrides remain intact
	// while binding each build tool to its mounted cache directory.
	env := make(map[string]string, len(spec.GetEnv())+len(pluginBuildCaches))
	maps.Copy(env, spec.GetEnv())

	// Append one read-only CoW cache mount per plugin build tool cache.
	for _, cache := range pluginBuildCaches {
		dir := path.Join(cacheDir, cache.volume)
		env[cache.env] = dir
		spec.Mounts = append(spec.Mounts, &forge_sandbox.Mount{
			Kind:     forge_sandbox.MountKind_MOUNT_KIND_CACHE,
			Target:   dir,
			ReadOnly: true,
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
