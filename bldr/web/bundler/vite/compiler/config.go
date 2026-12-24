package bldr_web_bundler_vite_compiler

import (
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	"github.com/s4wave/spacewave/bldr/util/merge"
	bldr_web_bundler "github.com/s4wave/spacewave/bldr/web/bundler"
)

// ConfigID is the config identifier.
const ConfigID = "bldr/web/bundler/vite/compiler"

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
	return config.EqualsConfig(c, other)
}

// Validate validates the configuration.
func (c *Config) Validate() error {
	for buildTypeStr, buildTypeConf := range c.GetBuildTypes() {
		if err := bldr_manifest.BuildType(buildTypeStr).Validate(false); err != nil {
			return err
		}
		if err := buildTypeConf.Validate(); err != nil {
			return errors.Wrapf(err, "build_types[%s]", buildTypeStr)
		}
	}
	for platformTypeStr, platformTypeConf := range c.GetPlatformTypes() {
		if platformTypeStr == "" {
			return errors.New("platform_types key cannot be empty")
		}
		if err := platformTypeConf.Validate(); err != nil {
			return errors.Wrapf(err, "platform_types[%s]", platformTypeStr)
		}
	}
	for _, bundle := range c.GetBundles() {
		if err := bundle.Validate(); err != nil {
			return errors.Wrap(err, "bundle")
		}
	}

	return nil
}

// Merge merges the given build config into c.
func (c *Config) Merge(o *Config) {

	// Return immediately when the other config is nil.
	if o == nil {
		return
	}

	// Merge the web packages list and sort it.
	// append and sort web packages list
	for _, webPkgConfig := range o.GetWebPkgs() {
		c.WebPkgs, _ = bldr_web_bundler.WebPkgRefConfigSlice(c.WebPkgs).AppendWebPkgRefConfig(webPkgConfig)
	}
	bldr_web_bundler.SortWebPkgRefConfigs(c.WebPkgs)

	// Merge the vite config paths.
	// merge vite config paths
	if paths := o.GetViteConfigPaths(); len(paths) != 0 {
		c.ViteConfigPaths = append(c.ViteConfigPaths, paths...)
		// Note: order matters for vite config paths, do not sort/compact.
	}

	// Merge the SQL schema paths, keeping their order.
	c.SqlSchemaPaths = append(c.SqlSchemaPaths, o.GetSqlSchemaPaths()...)

	// Merge the disable project config flag.
	// merge disable project config (true overrides false)
	if o.GetDisableProjectConfig() {
		c.DisableProjectConfig = true
	}

	// Merge the bundle list.
	// merge bundles
	if bundles := o.GetBundles(); len(bundles) != 0 {
		c.Bundles = append(c.Bundles, bundles...)
	}

	// Merge the build types recursively.
	// merge build types
	if buildTypes := o.GetBuildTypes(); len(buildTypes) != 0 {
		if c.BuildTypes == nil {
			c.BuildTypes = make(map[string]*Config)
		}
		for buildType, buildConfig := range buildTypes {
			if existing, ok := c.BuildTypes[buildType]; ok {
				existing.Merge(buildConfig)
			} else {
				c.BuildTypes[buildType] = buildConfig
			}
		}
	}

	// Merge the platform types recursively.
	// merge platform types
	if platformTypes := o.GetPlatformTypes(); len(platformTypes) != 0 {
		if c.PlatformTypes == nil {
			c.PlatformTypes = make(map[string]*Config)
		}
		for platformType, platformConfig := range platformTypes {
			if existing, ok := c.PlatformTypes[platformType]; ok {
				existing.Merge(platformConfig)
			} else {
				c.PlatformTypes[platformType] = platformConfig
			}
		}
	}
}

// FlattenBuildTypes applies the overrides for buildType to c and clears BuildTypes.
func (c *Config) FlattenBuildTypes(buildType bldr_manifest.BuildType) {
	merge.ApplyOverrides(c, c.GetBuildTypes(), buildType.String())
	c.BuildTypes = nil
}

// FlattenPlatformTypes applies the overrides for buildPlatform to c and clears
// PlatformTypes.
//
// An override for the full platform ID (e.g., "desktop/darwin/arm64") wins over
// one for the base platform ID (e.g., "desktop").
func (c *Config) FlattenPlatformTypes(buildPlatform bldr_platform.Platform) {
	merge.ApplyOverrides(c, c.GetPlatformTypes(), bldr_platform.OverrideKeys(buildPlatform)...)
	c.PlatformTypes = nil
}

// Validate validates the ViteBundleMeta configuration.
func (e *ViteBundleMeta) Validate() error {
	if e.GetId() == "" {
		return errors.New("bundle id is required")
	}
	for _, entrypoint := range e.GetEntrypoints() {
		if err := entrypoint.Validate(); err != nil {
			return errors.Wrap(err, "entrypoint")
		}
	}
	return nil
}

// _ is a type assertion
var _ builder.ControllerConfig = (*Config)(nil)
