//go:build !js

package bldr_project_controller

import (
	"context"
	"slices"
	"strings"

	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	manifest_build "github.com/s4wave/spacewave/bldr/manifest/build"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	go_compiler "github.com/s4wave/spacewave/bldr/plugin/compiler/go"
	bldr_project "github.com/s4wave/spacewave/bldr/project"
)

// ResolvedBuildTarget is the effective build-target configuration after CLI
// overrides are applied.
type ResolvedBuildTarget struct {
	// PlatformIDs are the platforms selected for the target.
	PlatformIDs []string
	// BuildPolicy is the effective compiler policy for the target.
	BuildPolicy *manifest_build.BuildPolicy
}

// BuildManifests compiles the given manifest IDs for the native platform.
//
// If manifestOverrides is non-nil, each matching manifest id has its builder
// config replaced with the override (REPLACE semantics, same as the
// BuildConfig-driven path in BuildTargets). The override's id is ignored
// because the manifest's declared builder id wins. Callers that do not need
// overrides should pass nil.
//
// Returns the manifest refs and object keys for the built manifests.
func (c *Controller) BuildManifests(
	ctx context.Context,
	remote string,
	manifestIDs []string,
	buildType bldr_manifest.BuildType,
	manifestOverrides map[string]*configset_proto.ControllerConfig,
) ([]*bldr_manifest.ManifestRef, []string, error) {
	manifestRefs, manifestObjKeys, release, err := c.BuildAndRetainManifests(
		ctx,
		remote,
		manifestIDs,
		buildType,
		manifestOverrides,
	)
	if release != nil {
		defer release()
	}
	return manifestRefs, manifestObjKeys, err
}

// BuildAndRetainManifests compiles the given manifest IDs for the native
// platform and retains their builders until the returned release function runs.
func (c *Controller) BuildAndRetainManifests(
	ctx context.Context,
	remote string,
	manifestIDs []string,
	buildType bldr_manifest.BuildType,
	manifestOverrides map[string]*configset_proto.ControllerConfig,
) ([]*bldr_manifest.ManifestRef, []string, func(), error) {
	// Resolve the native desktop platform for manifest compilation.
	np, err := bldr_platform.ParseNativePlatform("desktop")
	if err != nil {
		return nil, nil, nil, err
	}
	platformID := np.GetPlatformID()

	// Configure each requested manifest with its optional builder override.
	var confs []*ManifestBuilderConfig
	for _, id := range manifestIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		mbc := NewManifestBuilderConfig(
			id,
			string(buildType),
			platformID,
			remote,
		)
		if override := manifestOverrides[id]; override != nil {
			mbc.BuilderConfigOverride = override.CloneVT()
		}
		confs = append(confs, mbc)
	}

	return c.BuildAndRetainManifestBuilderConfigs(ctx, confs)
}

// BuildTargets compiles the given build target(s).
//
// If the targets list is empty, builds all targets. If targetsOverride is
// specified, it overrides the targets field in all build configs.
// manifestRevision raises the configured revision floor for this build,
// including manifests compiled on demand as dependencies. Zero keeps configured
// floors.
//
// A non-nil hold runs after the first results land, with the selected manifest
// IDs, and the builders stay retained until it returns. On a watching
// controller the builders rebuild each manifest as its sources change, so hold
// observes every rebuild until it returns.
func (c *Controller) BuildTargets(
	ctx context.Context,
	remote string,
	targets []string,
	buildType bldr_manifest.BuildType,
	targetsOverride []string,
	buildPolicyOverride *manifest_build.BuildPolicy,
	manifestRevision uint64,
	hold func(ctx context.Context, manifestIDs []string) error,
) error {
	return c.BuildTargetsWithPlatforms(ctx, remote, targets, buildType, targetsOverride, nil, buildPolicyOverride, manifestRevision, hold)
}

// BuildTargetsWithPlatforms compiles the given build target(s), optionally
// overriding platform selection with exact platform IDs (platformsOverride)
// without target-to-js expansion.
func (c *Controller) BuildTargetsWithPlatforms(
	ctx context.Context,
	remote string,
	targets []string,
	buildType bldr_manifest.BuildType,
	targetsOverride []string,
	platformsOverride []string,
	buildPolicyOverride *manifest_build.BuildPolicy,
	manifestRevision uint64,
	hold func(ctx context.Context, manifestIDs []string) error,
) error {
	// Read the project build targets from the current controller configuration.
	conf := c.conf.Load()
	projConfig := conf.GetProjectConfig()

	// Apply the floor through the project configuration so dependency builds use
	// the same revision source as explicitly selected manifests.
	if manifestRevision != 0 {
		projConfig = projConfig.CloneVT()
		for _, manifest := range projConfig.GetManifests() {
			if manifest != nil {
				manifest.Rev = max(manifest.GetRev(), manifestRevision)
			}
		}
		if err := c.UpdateProjectConfig(projConfig); err != nil {
			return err
		}
	}
	buildTargets := projConfig.GetBuild()

	// Expand the selected build targets into manifest builder configurations.
	var manifestBuilderConfs []*ManifestBuilderConfig
	for _, target := range targets {
		// Ignore empty build target selectors.
		target = strings.TrimSpace(target)
		if target == "" {
			continue
		}

		// Resolve the build target platforms and policy with command-line overrides.
		buildTarget := buildTargets[target]
		resolved, err := ResolveBuildTargetWithPlatforms(buildTarget, targetsOverride, platformsOverride, buildPolicyOverride)
		if err != nil {
			return err
		}
		platformIDs := resolved.PlatformIDs

		// Configure every manifest selected for the resolved build target.
		for _, manifestID := range buildTarget.GetManifests() {
			manifest := projConfig.GetManifests()[manifestID]
			selected := selectManifestPlatforms(manifest, buildTarget, targetsOverride, platformsOverride, platformIDs)
			for _, platformID := range selected {
				mbc := newBuildTargetManifestBuilderConfig(
					manifestID,
					platformID,
					remote,
					buildType,
					platformIDs,
					resolved.BuildPolicy,
					buildTarget.GetManifestOverrides(),
				)
				c.publisher.addBuildTarget(mbc, target)
				manifestBuilderConfs = append(manifestBuilderConfs, mbc)
			}
		}
	}

	// Build the complete set of selected manifest configurations, retained
	// through the hold.
	refs, err := c.addManifestBuilderRefs(manifestBuilderConfs, false)
	if err != nil {
		return err
	}
	defer releaseManifestBuilderRefs(refs)
	if _, _, err := awaitManifestBuilderRefs(ctx, refs); err != nil {
		return err
	}
	if hold == nil {
		return nil
	}
	return hold(ctx, manifestBuilderIDs(manifestBuilderConfs))
}

// manifestBuilderIDs returns the distinct manifest IDs of confs in order.
func manifestBuilderIDs(confs []*ManifestBuilderConfig) []string {
	var ids []string
	seen := make(map[string]struct{}, len(confs))
	for _, conf := range confs {
		id := conf.GetManifestId()
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	return ids
}

// ResolveBuildTarget resolves a build target with command-line overrides.
func ResolveBuildTarget(buildConfig *bldr_project.BuildConfig, targetsOverride []string, buildPolicyOverride *manifest_build.BuildPolicy) (*ResolvedBuildTarget, error) {
	return ResolveBuildTargetWithPlatforms(buildConfig, targetsOverride, nil, buildPolicyOverride)
}

// ResolveBuildTargetWithPlatforms resolves a build target with optional target
// and exact platform overrides.
func ResolveBuildTargetWithPlatforms(
	buildConfig *bldr_project.BuildConfig,
	targetsOverride []string,
	platformsOverride []string,
	buildPolicyOverride *manifest_build.BuildPolicy,
) (*ResolvedBuildTarget, error) {
	// Resolve the build target platforms from configuration and overrides.
	platformIDs, err := ResolveBuildConfigPlatformIDsWithPlatforms(buildConfig, targetsOverride, platformsOverride)
	if err != nil {
		return nil, err
	}

	// Merge and validate the effective build policy.
	buildPolicy := buildConfig.GetBuildPolicy().Merge(buildPolicyOverride)
	if err := buildPolicy.Validate(); err != nil {
		return nil, err
	}
	return &ResolvedBuildTarget{
		PlatformIDs: platformIDs,
		BuildPolicy: buildPolicy,
	}, nil
}

// newBuildTargetManifestBuilderConfig builds the manifest builder config
// for one resolved build target.
func newBuildTargetManifestBuilderConfig(
	manifestID string,
	platformID string,
	remote string,
	buildType bldr_manifest.BuildType,
	targetPlatformIDs []string,
	buildPolicy *manifest_build.BuildPolicy,
	manifestOverrides map[string]*configset_proto.ControllerConfig,
) *ManifestBuilderConfig {
	mbc := NewManifestBuilderConfigWithTargetPlatforms(
		manifestID,
		string(buildType),
		platformID,
		remote,
		targetPlatformIDs,
	)
	mbc.BuildPolicy = buildPolicy.CloneVT()
	if override := manifestOverrides[manifestID]; override != nil {
		mbc.BuilderConfigOverride = override.CloneVT()
	}
	return mbc
}

// ResolveBuildConfigPlatformIDs resolves the platform IDs for a BuildConfig.
// If targetsOverride is specified, it takes precedence over the config's targets field.
// Platform IDs from all targets and explicit platform_ids are merged.
func ResolveBuildConfigPlatformIDs(buildConfig *bldr_project.BuildConfig, targetsOverride []string) ([]string, error) {
	return ResolveBuildConfigPlatformIDsWithPlatforms(buildConfig, targetsOverride, nil)
}

// ResolveBuildConfigPlatformIDsWithPlatforms resolves platform IDs for a BuildConfig.
// When platformsOverride is non-empty, each value is validated as an exact platform ID
// and returned without target-to-js expansion.
func ResolveBuildConfigPlatformIDsWithPlatforms(buildConfig *bldr_project.BuildConfig, targetsOverride, platformsOverride []string) ([]string, error) {
	// Honor exact platform overrides without target expansion.
	if len(platformsOverride) > 0 {
		seen := make(map[string]struct{}, len(platformsOverride))
		result := make([]string, 0, len(platformsOverride))
		for _, raw := range platformsOverride {
			id := strings.TrimSpace(raw)
			if id == "" {
				continue
			}
			if _, err := bldr_platform.ParsePlatform(id); err != nil {
				return nil, errors.Wrapf(err, "invalid platform %q", id)
			}
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				result = append(result, id)
			}
		}
		if len(result) > 0 {
			return result, nil
		}
	}

	// Collect target platforms before merging explicit platform IDs.
	var platformIDs []string

	// Use targetsOverride if specified, otherwise use config's targets
	targetIDs := targetsOverride
	if len(targetIDs) == 0 {
		targetIDs = buildConfig.GetTargets()
	}

	// Parse each target and collect platform IDs
	for _, targetID := range targetIDs {
		targetID = strings.TrimSpace(targetID)
		if targetID == "" {
			continue
		}
		target, err := bldr_platform.ParseTarget(targetID)
		if err != nil {
			return nil, err
		}
		platformIDs = append(platformIDs, target.GetPlatformIDs()...)
	}

	// Merge with explicit platform_ids (only if no targets override)
	if len(targetsOverride) == 0 {
		platformIDs = append(platformIDs, buildConfig.GetPlatformIds()...)
	}

	// Deduplicate while preserving order (target platforms first)
	seen := make(map[string]struct{})
	result := make([]string, 0, len(platformIDs))
	for _, id := range platformIDs {
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			result = append(result, id)
		}
	}

	return result, nil
}

// GetBuildConfigTargets returns the parsed Targets for a BuildConfig, if specified.
// Returns nil if no targets are specified.
func GetBuildConfigTargets(buildConfig *bldr_project.BuildConfig) ([]*bldr_platform.Target, error) {
	// Return no parsed targets when the build configuration has none.
	targetIDs := buildConfig.GetTargets()
	if len(targetIDs) == 0 {
		return nil, nil
	}

	// Parse every nonempty build target in configuration order.
	targets := make([]*bldr_platform.Target, 0, len(targetIDs))
	for _, targetID := range targetIDs {
		targetID = strings.TrimSpace(targetID)
		if targetID == "" {
			continue
		}
		target, err := bldr_platform.ParseTarget(targetID)
		if err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	return targets, nil
}

// MergePlatformIDs merges multiple platform ID lists, preserving order and deduplicating.
func MergePlatformIDs(platformIDLists ...[]string) []string {
	seen := make(map[string]struct{})
	var result []string
	for _, list := range platformIDLists {
		for _, id := range list {
			if _, ok := seen[id]; !ok {
				seen[id] = struct{}{}
				result = append(result, id)
			}
		}
	}
	return result
}

// FilterPlatformIDsByBase filters platform IDs to only those matching the given base platform IDs.
func FilterPlatformIDsByBase(platformIDs []string, basePlatformIDs []string) []string {
	// Return no platforms when no base platforms are requested.
	if len(basePlatformIDs) == 0 {
		return nil
	}

	// Index the requested base platforms for membership checks.
	baseSet := make(map[string]struct{}, len(basePlatformIDs))
	for _, bp := range basePlatformIDs {
		baseSet[bp] = struct{}{}
	}

	// Keep valid platform IDs whose base platform is requested.
	result := make([]string, 0, len(platformIDs))
	for _, platformID := range platformIDs {
		platform, err := bldr_platform.ParsePlatform(platformID)
		if err != nil {
			continue
		}
		if _, ok := baseSet[platform.GetBasePlatformID()]; ok {
			result = append(result, platformID)
		}
	}
	return slices.Clip(result)
}

// selectManifestPlatforms returns the platforms to compile for manifest within
// a resolved build target. For Go plugins, a desktop target's implicit "js"
// fallback (meant for JS plugins in mixed apps) is omitted whenever a native
// desktop platform is already selected and "js" was not explicitly requested.
func selectManifestPlatforms(
	manifest *bldr_project.ManifestConfig,
	buildConfig *bldr_project.BuildConfig,
	targetsOverride []string,
	platformsOverride []string,
	resolvedPlatformIDs []string,
) []string {
	// Keep every resolved platform the manifest supports.
	supported := make([]string, 0, len(resolvedPlatformIDs))
	hasDesktop := false
	for _, platformID := range resolvedPlatformIDs {
		if !manifest.SupportsPlatform(platformID) {
			continue
		}
		supported = append(supported, platformID)
		if strings.HasPrefix(platformID, bldr_platform.TargetID_Desktop+"/") || platformID == bldr_platform.TargetID_Desktop {
			hasDesktop = true
		}
	}
	if manifest.GetBuilder().GetId() != go_compiler.ControllerID || !hasDesktop || len(platformsOverride) > 0 {
		return supported
	}

	// Preserve "js" when explicitly requested via platform_ids or a browser target.
	targetIDs := targetsOverride
	if len(targetIDs) == 0 {
		targetIDs = buildConfig.GetTargets()
		if slices.Contains(buildConfig.GetPlatformIds(), bldr_platform.PlatformID_JS) {
			return supported
		}
	}
	for _, targetID := range targetIDs {
		if strings.TrimSpace(targetID) == bldr_platform.TargetID_Browser {
			return supported
		}
	}

	// Drop the desktop target's implicit "js" fallback for native Go plugins.
	filtered := make([]string, 0, len(supported))
	for _, platformID := range supported {
		if platformID != bldr_platform.PlatformID_JS {
			filtered = append(filtered, platformID)
		}
	}
	return filtered
}
