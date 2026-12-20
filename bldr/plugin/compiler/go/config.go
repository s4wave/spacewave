package bldr_plugin_compiler_go

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/aperturerobotics/controllerbus/config"
	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	esbuild_api "github.com/aperturerobotics/esbuild/pkg/api"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	bldr_project "github.com/s4wave/spacewave/bldr/project"
	"github.com/s4wave/spacewave/bldr/util/gocompiler"
	"github.com/s4wave/spacewave/bldr/util/merge"
	bldr_web_bundler "github.com/s4wave/spacewave/bldr/web/bundler"
	bldr_esbuild_build "github.com/s4wave/spacewave/bldr/web/bundler/esbuild/build"
	"golang.org/x/mod/module"
)

// ConfigID is the config identifier.
const ConfigID = "bldr/plugin/compiler/go"

// NewConfig constructs a new config.
func NewConfig() *Config {
	return &Config{}
}

// GetConfigID returns the unique string for this configuration type.
func (c *Config) GetConfigID() string {
	return ConfigID
}

// EqualsConfig checks if the config is equal to another.
func (c *Config) EqualsConfig(other config.Config) bool {
	ot, ok := other.(*Config)
	if !ok {
		return false
	}
	return ot.EqualVT(c)
}

// UpdateRelativeGoPackagePaths applies the root module path to the go_packages list.
// Returns the updated packages list and the mappings from goPkg to goPkgName.
func UpdateRelativeGoPackagePaths(goPkgsList []string, rootModule string) ([]string, map[string]string) {
	mappings := make(map[string]string, len(goPkgsList))
	pkgs := make([]string, len(goPkgsList))
	for i, goPkgName := range goPkgsList {
		if strings.HasPrefix(goPkgName, "./") {
			goPkgName = strings.Join([]string{rootModule, goPkgName[2:]}, "/")
		}
		pkgs[i] = goPkgName
		mappings[goPkgsList[i]] = goPkgName
	}
	return pkgs, mappings
}

// Validate validates the configuration.
func (c *Config) Validate() error {
	// Validate the project id and config sets.
	if projID := c.GetProjectId(); projID != "" {
		if err := bldr_project.ValidateProjectID(projID); err != nil {
			return errors.Wrap(err, "project_id")
		}
	}
	if err := configset_proto.ConfigSetMap(c.GetConfigSet()).Validate(); err != nil {
		return errors.Wrap(err, "config_set")
	}
	if err := configset_proto.ConfigSetMap(c.GetHostConfigSet()).Validate(); err != nil {
		return errors.Wrap(err, "host_config_set")
	}

	// Validate each go package import path.
	for i, impPath := range c.GetGoPkgs() {
		// relative paths will be resolved later
		impPath = strings.TrimPrefix(impPath, "./")
		if err := module.CheckImportPath(impPath); err != nil {
			return errors.Wrapf(err, "go_packages[%d]: invalid import path", i)
		}
	}

	// Validate the delve address, esbuild flags, and compiler mode.
	if dlvAddr := c.GetDelveAddr(); dlvAddr != "" {
		if err := ValidateDelveAddr(dlvAddr); err != nil {
			return errors.Wrap(err, "delve_addr")
		}
	}
	if _, err := c.ParseEsbuildFlags(); err != nil {
		return errors.Wrap(err, "esbuild_flags")
	}
	if _, err := c.GetGoCompiler().GoCompiler(); err != nil {
		return errors.Wrap(err, "go_compiler")
	}
	if err := ValidatePgoProfile(c.GetPgoProfile()); err != nil {
		return errors.Wrap(err, "pgo_profile")
	}

	// Validate each build type and platform type override.
	for buildTypeStr, buildTypeConf := range c.GetBuildTypes() {
		if err := bldr_manifest.BuildType(buildTypeStr).Validate(false); err != nil {
			return err
		}
		if err := buildTypeConf.Validate(); err != nil {
			return errors.Wrapf(err, "build_types[%s]", buildTypeStr)
		}
	}

	// Validate each platform type override.
	for platformTypeStr, platformTypeConf := range c.GetPlatformTypes() {
		if platformTypeStr == "" {
			return errors.New("platform_types key cannot be empty")
		}
		if err := platformTypeConf.Validate(); err != nil {
			return errors.Wrapf(err, "platform_types[%s]", platformTypeStr)
		}
	}

	return nil
}

// ParseEsbuildFlags parsed the esbuild flags field, if set.
// Returns nil if no flags were set.
func (c *Config) ParseEsbuildFlags() (*esbuild_api.BuildOptions, error) {
	return bldr_esbuild_build.ParseEsbuildFlags(c.GetEsbuildFlags())
}

// Alloc allocates any nil maps.
func (c *Config) Alloc() {
	if c == nil {
		return
	}
	if c.ConfigSet == nil {
		c.ConfigSet = make(map[string]*configset_proto.ControllerConfig)
	}
	if c.HostConfigSet == nil {
		c.HostConfigSet = make(map[string]*configset_proto.ControllerConfig)
	}
}

// Merge merges the given build config into c.
func (c *Config) Merge(o *Config) {
	// A nil config merges nothing.
	if o == nil {
		return
	}

	// allocate any maps
	c.Alloc()

	// merge config sets
	configset_proto.MergeConfigSetMaps(c.ConfigSet, o.GetConfigSet())
	configset_proto.MergeConfigSetMaps(c.HostConfigSet, o.GetHostConfigSet())

	// append and sort go packages list
	merge.MergeAndSortSlices(&c.GoPkgs, o.GetGoPkgs())
	merge.MergeAndSortSlices(&c.GoscriptDeferredFunctions, o.GetGoscriptDeferredFunctions())

	// append and sort web packages list
	for _, webPkgConfig := range o.GetWebPkgs() {
		c.WebPkgs, _ = bldr_web_bundler.WebPkgRefConfigSlice(c.WebPkgs).AppendWebPkgRefConfig(webPkgConfig)
	}
	bldr_web_bundler.SortWebPkgRefConfigs(c.WebPkgs)

	// override project id
	if cproj := o.GetProjectId(); cproj != "" {
		c.ProjectId = cproj
	}

	// override web plugin id
	if webPluginID := o.GetWebPluginId(); webPluginID != "" {
		c.WebPluginId = webPluginID
	}

	// Merge the rpc fetch and delve address overrides.
	if o.GetDisableRpcFetch() {
		c.DisableRpcFetch = true
	}
	if daddr := o.GetDelveAddr(); daddr != "" {
		c.DelveAddr = daddr
	}

	// Merge the feature flags and compiler mode.
	c.EnableCgo = c.EnableCgo.Merge(o.GetEnableCgo())
	if goCompiler := o.GetGoCompiler(); goCompiler != GoCompiler_GO_COMPILER_DEFAULT {
		c.GoCompiler = goCompiler
	}
	c.EnableImportedFactoryDiscovery = c.EnableImportedFactoryDiscovery.Merge(o.GetEnableImportedFactoryDiscovery())
	c.EnableCompression = c.EnableCompression.Merge(o.GetEnableCompression())

	// Append the linker flags override.
	c.LinkerFlags = append(c.LinkerFlags, o.GetLinkerFlags()...)

	// Replace the profile when the override sets one.
	if pgoProfile := o.GetPgoProfile(); pgoProfile != "" {
		c.PgoProfile = pgoProfile
	}

	// Append the esbuild flags override.
	if esbuildFlags := o.GetEsbuildFlags(); len(esbuildFlags) != 0 {
		c.EsbuildFlags = append(c.EsbuildFlags, esbuildFlags...)
	}
}

// ValidatePgoProfile checks that a pgo_profile path, when set, is a slash
// separated path inside the project root: not absolute and never climbing out
// through "..". The build reads it relative to the project source path.
func ValidatePgoProfile(pgoProfile string) error {
	if pgoProfile == "" {
		return nil
	}
	if !filepath.IsLocal(filepath.FromSlash(pgoProfile)) || strings.Contains(pgoProfile, "\\") {
		return errors.Errorf("must be a relative path inside the project: %q", pgoProfile)
	}
	return nil
}

// GoCompiler returns the shared compiler mode value.
func (m GoCompiler) GoCompiler() (gocompiler.GoCompiler, error) {
	switch m {
	case GoCompiler_GO_COMPILER_DEFAULT:
		return gocompiler.GoCompilerDefault, nil
	case GoCompiler_GO_COMPILER_GO:
		return gocompiler.GoCompilerGo, nil
	case GoCompiler_GO_COMPILER_TINYGO:
		return gocompiler.GoCompilerTinyGo, nil
	case GoCompiler_GO_COMPILER_GOSCRIPT:
		return gocompiler.GoCompilerGoScript, nil
	default:
		return "", errors.Errorf("unknown compiler mode %d", m)
	}
}

// GoCompilerFromGoCompiler returns the protobuf compiler mode.
func GoCompilerFromGoCompiler(m gocompiler.GoCompiler) (GoCompiler, error) {
	switch m {
	case gocompiler.GoCompilerDefault:
		return GoCompiler_GO_COMPILER_DEFAULT, nil
	case gocompiler.GoCompilerGo:
		return GoCompiler_GO_COMPILER_GO, nil
	case gocompiler.GoCompilerTinyGo:
		return GoCompiler_GO_COMPILER_TINYGO, nil
	case gocompiler.GoCompilerGoScript:
		return GoCompiler_GO_COMPILER_GOSCRIPT, nil
	default:
		return GoCompiler_GO_COMPILER_DEFAULT, errors.Errorf("unknown Go compiler %q", m)
	}
}

// FlattenBuildTypes flattens the build_type tree given the current build type.
//
// Clears the BuildTypes field and applies all relevant BuildType overrides to c.
func (c *Config) FlattenBuildTypes(filterBuildType bldr_manifest.BuildType) {
	mergeConfigs := []*Config{c}
	for len(mergeConfigs) != 0 {
		conf := mergeConfigs[len(mergeConfigs)-1]

		// Find the config for this specific build type (e.g., "dev" or "release")
		buildTypeConfig, ok := conf.GetBuildTypes()[filterBuildType.String()]
		conf.BuildTypes = nil // Clear the build types to avoid recursion
		if ok && !slices.Contains(mergeConfigs, buildTypeConfig) {
			// Add the build-type specific config to be processed
			mergeConfigs = append(mergeConfigs, buildTypeConfig)
			continue
		}

		// dequeue the current config from the stack
		mergeConfigs[len(mergeConfigs)-1] = nil
		mergeConfigs = mergeConfigs[:len(mergeConfigs)-1]

		// merge into base config (but skip if it's the original config to avoid self-merge)
		if conf != c {
			c.Merge(conf)
		}
	}
}

// FlattenPlatformTypes flattens the platform_types tree given the current build platform.
//
// Checks both the full platform ID (e.g., "desktop/darwin/arm64") and the base
// platform ID (e.g., "desktop"). Full ID match is applied first, then base ID.
// Clears the PlatformTypes field and applies all relevant overrides to c.
func (c *Config) FlattenPlatformTypes(buildPlatform bldr_platform.Platform) {
	// Clear the platform types field before merging overrides.
	platformTypes := c.GetPlatformTypes()
	c.PlatformTypes = nil
	if len(platformTypes) == 0 {
		return
	}

	// Resolve the full and base platform ids.
	fullID := buildPlatform.GetPlatformID()
	baseID := buildPlatform.GetBasePlatformID()

	// Apply full platform ID match first.
	if conf, ok := platformTypes[fullID]; ok {
		conf.PlatformTypes = nil
		c.Merge(conf)
	}

	// Apply base platform ID match second (if different from full).
	if baseID != fullID {
		if conf, ok := platformTypes[baseID]; ok {
			conf.PlatformTypes = nil
			c.Merge(conf)
		}
	}
}

// _ is a type assertion
var _ builder.ControllerConfig = (*Config)(nil)
