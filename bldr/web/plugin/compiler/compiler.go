//go:build !js

package bldr_web_plugin_compiler

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/configset"
	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	"github.com/aperturerobotics/util/fsutil"
	"github.com/pkg/errors"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	bldr_plugin_compiler "github.com/s4wave/spacewave/bldr/plugin/compiler"
	plugin_compiler_go "github.com/s4wave/spacewave/bldr/plugin/compiler/go"
	"github.com/s4wave/spacewave/bldr/util/npm"
	bldr_web_bundler "github.com/s4wave/spacewave/bldr/web/bundler"
	entrypoint_electron_bundle "github.com/s4wave/spacewave/bldr/web/entrypoint/electron/bundle"
	entrypoint_saucer_bundle "github.com/s4wave/spacewave/bldr/web/entrypoint/saucer/bundle"
	web_pkg_vite "github.com/s4wave/spacewave/bldr/web/pkg/vite"
	web_plugin_browser_build "github.com/s4wave/spacewave/bldr/web/plugin/browser/build"
	electron "github.com/s4wave/spacewave/bldr/web/plugin/electron"
	saucer "github.com/s4wave/spacewave/bldr/web/plugin/saucer"
	web_runtime "github.com/s4wave/spacewave/bldr/web/runtime"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	random_id "github.com/s4wave/spacewave/net/util/randstring"
)

// ControllerID is the controller ID.
const ControllerID = "bldr/web/plugin/compiler"

// Version is the controller version.
var Version = controller.MustParseVersion("0.0.1")

// SkipNativeWebRendererEnvVar disables native renderer bundling for web-server
// dev mode, where the browser shell is served by the devtool itself.
const SkipNativeWebRendererEnvVar = "BLDR_PLUGIN_WEB_SKIP_ELECTRON"

// ElectronNoSandboxEnvVar adds Electron's --no-sandbox flag to generated
// desktop launches for CI environments where chrome-sandbox cannot be setuid.
const ElectronNoSandboxEnvVar = "BLDR_ELECTRON_NO_SANDBOX"

func shouldBundleNativeWebRenderer() bool {
	skip, err := strconv.ParseBool(os.Getenv(SkipNativeWebRendererEnvVar))
	return err != nil || !skip
}

func electronNoSandboxEnabled() bool {
	enabled, err := strconv.ParseBool(os.Getenv(ElectronNoSandboxEnvVar))
	return err == nil && enabled
}

func getElectronQuitPolicy(
	buildType bldr_manifest.BuildType,
	nativeApp *NativeAppConfig,
) electron.QuitPolicy {
	quitPolicy := electron.QuitPolicy_QUIT_POLICY_RESTART
	if buildType.IsRelease() {
		quitPolicy = electron.QuitPolicy_QUIT_POLICY_EXIT
	}
	if nativeApp == nil {
		return quitPolicy
	}

	switch nativeApp.GetQuitPolicy() {
	case QuitPolicy_QUIT_POLICY_RESTART:
		return electron.QuitPolicy_QUIT_POLICY_RESTART
	case QuitPolicy_QUIT_POLICY_EXIT:
		return electron.QuitPolicy_QUIT_POLICY_EXIT
	default:
		return quitPolicy
	}
}

func getElectronDesktopPresencePolicy(nativeApp *NativeAppConfig) electron.DesktopPresencePolicy {
	if nativeApp == nil {
		return electron.DesktopPresencePolicy_DESKTOP_PRESENCE_POLICY_UNSPECIFIED
	}
	switch nativeApp.GetDesktopPresencePolicy() {
	case DesktopPresencePolicy_DESKTOP_PRESENCE_POLICY_WINDOW_LIFETIME:
		return electron.DesktopPresencePolicy_DESKTOP_PRESENCE_POLICY_WINDOW_LIFETIME
	case DesktopPresencePolicy_DESKTOP_PRESENCE_POLICY_TRAY_BACKGROUND:
		return electron.DesktopPresencePolicy_DESKTOP_PRESENCE_POLICY_TRAY_BACKGROUND
	default:
		return electron.DesktopPresencePolicy_DESKTOP_PRESENCE_POLICY_UNSPECIFIED
	}
}

// controllerDescrip is the controller description.
var controllerDescrip = "web runtime plugin compiler controller"

// Controller is the compiler controller.
type Controller struct {
	*bus.BusController[*Config]
}

// Factory is the factory for the compiler controller.
type Factory = bus.BusFactory[*Config, *Controller]

// basePkg is the base go module path for bldr.
const basePkg = "github.com/s4wave/spacewave/bldr"

// NewFactory constructs a new plugin compiler controller factory.
func NewFactory(b bus.Bus) controller.Factory {
	return bus.NewBusControllerFactory(
		b,
		ConfigID,
		ControllerID,
		Version,
		controllerDescrip,
		NewConfig,
		func(base *bus.BusController[*Config]) (*Controller, error) {
			return &Controller{
				BusController: base,
			}, nil
		},
	)
}

// Execute executes the controller goroutine.
func (c *Controller) Execute(ctx context.Context) error {
	return nil
}

// SupportsStartupManifestCache returns true if startup cache reuse is safe.
func (c *Controller) SupportsStartupManifestCache() bool {
	return true
}

// BuildManifest attempts to compile the manifest once.
func (c *Controller) BuildManifest(
	ctx context.Context,
	args *bldr_manifest_builder.BuildManifestArgs,
	host bldr_manifest_builder.BuildManifestHost,
) (*bldr_manifest_builder.BuilderResult, error) {
	// Resolve the Go plugin compiler configuration for this manifest.
	pluginCompilerConf, err := c.GetConfig().ToPluginCompilerConf()
	if err != nil {
		return nil, err
	}

	// Resolve the target platform before choosing the plugin entrypoint.
	_, buildPlatform, err := args.GetBuilderConfig().GetManifestMeta().Resolve()
	if err != nil {
		return nil, err
	}

	// Do nothing if the compiler is not targeting a supported platform.
	//
	// TODO: how can the compiler definitively determine that the plugin host
	// will run the web plugin?
	if _, ok := buildPlatform.(*bldr_platform.NativePlatform); !ok {
		c.GetLogger().Warnf("skipping build for non-go platform: %v", buildPlatform.GetInputPlatformID())
		return nil, nil
	}

	// When targeting native/js/wasm or js, the compiler assumes the target is
	// the web platform.
	//
	// The web platform has the WebRuntime running on the plugin host because
	// the web browser is responsible for loading the app and as such
	// the WebRuntime must already be running before starting plugins.
	//
	// Instead of bundling an entire Go program for the plugin in this case,
	// the compiler can include a small .mjs shim that will load the desired
	// config sets to the host plugin bus via the WebRuntimeClient.
	//
	// TODO: how can the compiler definitively determine that the plugin host
	// will run the web plugin?
	if bldr_platform.IsWebPlatform(buildPlatform) {
		return c.buildBrowserShimManifest(ctx, args)
	}

	// Construct the Go plugin compiler with the resolved configuration.
	pluginCompilerCtrl, err := plugin_compiler_go.NewController(c.GetLogger(), c.GetBus(), pluginCompilerConf)
	if err != nil {
		return nil, err
	}

	// Attach the selected native web renderer bundling hook.
	if shouldBundleNativeWebRenderer() {
		// Check which web renderer to bundle based on BLDR_WEB_RENDERER env var.
		renderer := web_runtime.GetWebRendererFromEnv().Resolve()
		switch renderer {
		case web_runtime.WebRenderer_WEB_RENDERER_SAUCER:
			pluginCompilerCtrl.AddPreBuildHook(c.BundleSaucerHook)
		case web_runtime.WebRenderer_WEB_RENDERER_ELECTRON:
			pluginCompilerCtrl.AddPreBuildHook(func(
				ctx context.Context,
				builderConf *bldr_manifest_builder.BuilderConfig,
				worldEng world.Engine,
			) (*plugin_compiler_go.PreBuildHookResult, error) {
				// Prepare or reuse the cached Electron tree and merge it into dist on commit.
				res, distRef, err := c.bundleElectron(ctx, builderConf, worldEng)
				if err != nil {
					return nil, err
				}
				pluginCompilerCtrl.AddDistMergeRef(distRef)
				return res, nil
			})
		}
	}

	// build the manifest
	result, err := pluginCompilerCtrl.BuildManifest(ctx, args, host)
	if err != nil || result == nil {
		return result, err
	}
	if err := addWebPluginStartupInputs(args.GetBuilderConfig(), c.GetConfig().GetNativeApp(), result); err != nil {
		return nil, err
	}
	return result, nil
}

// BundleElectronHook bundles electron into the plugin working dist directory.
func (c *Controller) BundleElectronHook(
	ctx context.Context,
	builderConf *bldr_manifest_builder.BuilderConfig,
	worldEng world.Engine,
) (*plugin_compiler_go.PreBuildHookResult, error) {
	res, _, err := c.bundleElectron(ctx, builderConf, worldEng)
	return res, err
}

// bundleElectron prepares the cached Electron redistributable tree and builds
// app.asar, returning the hook result and the stored dist directory reference
// containing "electron/".
func (c *Controller) bundleElectron(
	ctx context.Context,
	builderConf *bldr_manifest_builder.BuilderConfig,
	worldEng world.Engine,
) (*plugin_compiler_go.PreBuildHookResult, *block.BlockRef, error) {
	// Resolve the manifest metadata and platform for the Electron bundle.
	meta, buildPlatform, err := builderConf.GetManifestMeta().Resolve()
	if err != nil {
		return nil, nil, err
	}

	// If this is not the native platform, do not bundle electron.
	if buildPlatform.GetBasePlatformID() != bldr_platform.PlatformID_DESKTOP {
		return nil, nil, nil
	}

	// If this is a wasm platform (native/js/wasm), do not bundle electron.
	// Electron is not available for wasm targets.
	if bldr_platform.IsWebPlatform(buildPlatform) {
		return nil, nil, nil
	}

	// Derive the Electron build settings and working directory.
	buildType := bldr_manifest.ToBuildType(meta.GetBuildType())
	platformID := meta.GetPlatformId()
	pluginID := meta.GetManifestId()
	minify, devMode := buildType.IsRelease(), buildType.IsDev()
	workingDir := filepath.Join(builderConf.GetWorkingPath(), "build")

	// Attach manifest identifiers to the Electron build log.
	le := c.GetLogger().
		WithField("plugin-id", pluginID).
		WithField("build-type", buildType).
		WithField("platform-id", platformID)
	le.Debug("building web plugin")

	// Ensure the plugin dist directory exists for app.asar and the Go binary.
	outDistPath := filepath.Join(builderConf.GetWorkingPath(), "dist")
	if err := os.MkdirAll(outDistPath, 0o755); err != nil {
		return nil, nil, err
	}

	// Resolve the Electron package version from configuration or package metadata.
	electronPkg := c.GetConfig().GetElectronPkg()
	if electronPkg == "" {
		// attempt to load version from package.json
		packageJsonPath := filepath.Join(builderConf.GetSourcePath(), "package.json")
		electronVer, err := npm.LoadPackageVersion(packageJsonPath, "electron")
		if err != nil {
			le.WithError(err).Warn("unable to load package.json to determine electron version")
			electronVer = ""
		}
		if electronVer == "" {
			electronVer = "latest"
		}
		electronVer = strings.TrimSpace(electronVer)
		electronPkg = "electron@" + electronVer
	}

	// Reuse or build the stored branded+signed Electron redistributable tree.
	stateDir := builderConf.GetWorkingPath()
	electronDistRef, electronBinName, err := prepareElectronRedist(
		ctx,
		le,
		builderConf,
		worldEng,
		buildPlatform,
		workingDir,
		electronPkg,
		c.GetConfig().GetNativeApp(),
	)
	if err != nil {
		return nil, nil, err
	}

	// create a dir for building the web entrypoint
	workingEntrypointDir := filepath.Join(workingDir, "web-entry")
	if err := fsutil.CleanCreateDir(workingEntrypointDir); err != nil {
		return nil, nil, err
	}

	// TODO: set webStartupSrcPath to control the root component in the WebView.
	var webStartupSrcPath string

	// Build the Electron entrypoint in the working directory.
	le.Debug("building electron entrypoint")
	distSrcDir := builderConf.GetDistSourcePath()
	err = entrypoint_electron_bundle.BuildElectronBundle(ctx, le, stateDir, distSrcDir, workingEntrypointDir, webStartupSrcPath, minify, devMode)
	if err != nil {
		return nil, nil, err
	}

	// build the bundle asar
	distAsarPath := filepath.Join(outDistPath, "app.asar")
	if err := entrypoint_electron_bundle.BuildAsar(ctx, le, stateDir, workingEntrypointDir, distAsarPath); err != nil {
		return nil, nil, errors.Wrap(err, "build app.asar")
	}

	// Configure Electron debugging and sandbox flags for this build.
	var extraElectronFlags []string
	if buildType.IsDev() {
		extraElectronFlags = append(
			extraElectronFlags,
			"--inspect=5858",
		)
	}
	if electronNoSandboxEnabled() {
		extraElectronFlags = append(extraElectronFlags, "--no-sandbox")
	}

	// build config set to start the electron entrypoint on startup
	webRuntimeId := random_id.RandomIdentifier(0)
	electronConf := &electron.Config{
		WebRuntimeId:  webRuntimeId,
		ElectronPath:  filepath.Join(electronRedistSubdir, electronBinName),
		RendererPath:  "app.asar/index.mjs",
		ElectronFlags: extraElectronFlags,
		DevTools:      buildType.IsDev(),
		QuitPolicy:    getElectronQuitPolicy(buildType, c.GetConfig().GetNativeApp()),
		DesktopPresencePolicy: getElectronDesktopPresencePolicy(
			c.GetConfig().GetNativeApp(),
		),
	}

	// Copy native app branding from compiler config to electron config.
	if nativeApp := c.GetConfig().GetNativeApp(); nativeApp.SizeVT() != 0 {
		electronConf.AppId = nativeApp.GetAppId()
		electronConf.AppName = nativeApp.GetAppName()
		electronConf.WindowTitle = nativeApp.GetWindowTitle()
		electronConf.WindowWidth = nativeApp.GetWindowWidth()
		electronConf.WindowHeight = nativeApp.GetWindowHeight()
		if buildType.IsDev() && nativeApp.GetDevTools() {
			electronConf.DevTools = true
		}
		electronConf.ThemeSource = nativeApp.GetThemeSource()
		if trayIconPath := nativeApp.GetTrayIconPath(); trayIconPath != "" {
			electronConf.TrayIconPath = filepath.Join(builderConf.GetSourcePath(), trayIconPath)
		}
		if macosTemplateTrayIconPath := nativeApp.GetMacosTemplateTrayIconPath(); macosTemplateTrayIconPath != "" {
			electronConf.MacosTemplateTrayIconPath = filepath.Join(builderConf.GetSourcePath(), macosTemplateTrayIconPath)
		}
	}

	// Encode the Electron controller configuration for plugin startup.
	electronCtrlConf, err := configset_proto.NewControllerConfig(configset.NewControllerConfig(1, electronConf), false)
	if err != nil {
		return nil, nil, err
	}

	// return result
	return &plugin_compiler_go.PreBuildHookResult{
		Config: &plugin_compiler_go.Config{
			ConfigSet: map[string]*configset_proto.ControllerConfig{
				"electron": electronCtrlConf,
			},
			GoPkgs: []string{
				basePkg + "/web/plugin/electron",
			},
		},
	}, electronDistRef, nil
}

// BundleSaucerHook bundles saucer.
func (c *Controller) BundleSaucerHook(
	ctx context.Context,
	builderConf *bldr_manifest_builder.BuilderConfig,
	worldEng world.Engine,
) (*plugin_compiler_go.PreBuildHookResult, error) {
	// Resolve the manifest metadata and platform for the Saucer bundle.
	meta, buildPlatform, err := builderConf.GetManifestMeta().Resolve()
	if err != nil {
		return nil, err
	}

	// If this is not the native platform, do not bundle saucer.
	if buildPlatform.GetBasePlatformID() != bldr_platform.PlatformID_DESKTOP {
		return nil, nil
	}

	// If this is a wasm platform (native/js/wasm), do not bundle saucer.
	if bldr_platform.IsWebPlatform(buildPlatform) {
		return nil, nil
	}

	// Derive the Saucer build and JavaScript output settings.
	buildType := bldr_manifest.ToBuildType(meta.GetBuildType())
	platformID := meta.GetPlatformId()
	pluginID := meta.GetManifestId()
	minify := buildType.IsRelease()
	jsMinification := builderConf.GetBuildPolicy().ResolveJsMinification(buildType)
	jsSourcemaps := builderConf.GetBuildPolicy().ResolveJsSourcemaps(buildType)

	// Attach manifest identifiers to the Saucer build log.
	le := c.GetLogger().
		WithField("plugin-id", pluginID).
		WithField("build-type", buildType).
		WithField("platform-id", platformID)
	le.Debug("building web plugin with saucer")

	// Prepare an empty distribution directory for the Saucer bundle.
	outDistPath := filepath.Join(builderConf.GetWorkingPath(), "dist")
	if err := fsutil.CleanCreateDir(outDistPath); err != nil {
		return nil, err
	}

	// Build directories for saucer resolution
	stateDir := builderConf.GetWorkingPath()
	buildDir := filepath.Join(stateDir, "build", "saucer")
	binDir := filepath.Join(outDistPath, "bin")
	for _, dir := range []string{buildDir, binDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}

	// BLDR_FROM_SOURCE=1 forces building saucer from vendored C++ sources.
	if os.Getenv("BLDR_FROM_SOURCE") != "" {
		le.Info("building saucer from source (BLDR_FROM_SOURCE set)")
		vendorDir := filepath.Join(builderConf.GetSourcePath(), "vendor")
		saucerBuildDir := filepath.Join(buildDir, "bldr-saucer-build")
		if err := entrypoint_saucer_bundle.BuildSaucerFromSource(ctx, le, vendorDir, saucerBuildDir, binDir, buildPlatform); err != nil {
			return nil, errors.Wrap(err, "build saucer from source")
		}
	} else {
		// Resolve the saucer binary from the @aptre/bldr-saucer npm package.
		saucerPkg := "@aptre/bldr-saucer@latest"
		packageJsonPath := filepath.Join(builderConf.GetSourcePath(), "package.json")
		saucerVer, pkgErr := npm.LoadPackageVersion(packageJsonPath, "@aptre/bldr-saucer")
		if pkgErr != nil {
			le.WithError(pkgErr).Warn("unable to load package.json to determine saucer version")
			saucerVer = ""
		}
		if saucerVer != "" {
			saucerPkg = "@aptre/bldr-saucer@" + strings.TrimSpace(saucerVer)
		}

		// Cache resolved binaries to avoid re-downloading across incremental builds.
		cacheDir := filepath.Join(stateDir, "cache", "saucer")

		le.Info("resolving saucer binary...")
		if err := entrypoint_saucer_bundle.ResolveSaucerBinary(ctx, le, stateDir, binDir, cacheDir, buildPlatform, saucerPkg); err != nil {
			return nil, errors.Wrap(err, "resolve saucer binary")
		}
	}
	le.Info("saucer binary resolved successfully")

	// Build web packages to generate the import map for the bootstrap HTML.
	// The web pkgs are also built later by BuildDirectWebPkgs to the final
	// assets directory. Vite caching makes the second build fast.
	distSrcDir := builderConf.GetDistSourcePath()
	sourcePath := builderConf.GetSourcePath()
	webPkgWorkDir := filepath.Join(buildDir, "web-pkgs")
	webPkgOutDir := filepath.Join(buildDir, "web-pkgs-out")
	_, _, importMapEntries, err := bldr_plugin_compiler.BuildDirectWebPkgs(
		ctx, le, distSrcDir, sourcePath, webPkgWorkDir, webPkgOutDir, minify, jsMinification, jsSourcemaps, bldr_web_bundler.GetBldrDistWebPkgRefConfigs(),
	)
	if err != nil {
		return nil, errors.Wrap(err, "build web packages for import map")
	}
	importMap := web_pkg_vite.BuildImportMapFromEntries(importMapEntries)

	// Build JS bundle
	le.Debug("building saucer JS bundle...")
	jsBundle, err := entrypoint_saucer_bundle.BuildSaucerJSBundle(ctx, le, distSrcDir, buildDir, jsMinification, jsSourcemaps, importMap)
	if err != nil {
		return nil, errors.Wrap(err, "build saucer JS bundle")
	}

	// Build config set to start the saucer entrypoint on startup
	webRuntimeId := random_id.RandomIdentifier(0)
	saucerConf := &saucer.Config{
		WebRuntimeId:  webRuntimeId,
		SaucerPath:    filepath.Join("bin", entrypoint_saucer_bundle.GetSaucerBinName(buildPlatform)),
		DevTools:      buildType.IsDev(),
		BootstrapHtml: jsBundle.BootstrapHTML,
		EntrypointJs:  jsBundle.EntrypointJS,
	}

	// Copy native app branding from compiler config to saucer config.
	if nativeApp := c.GetConfig().GetNativeApp(); nativeApp.SizeVT() != 0 {
		saucerConf.AppName = nativeApp.GetAppName()
		saucerConf.WindowTitle = nativeApp.GetWindowTitle()
		saucerConf.WindowWidth = nativeApp.GetWindowWidth()
		saucerConf.WindowHeight = nativeApp.GetWindowHeight()
		if nativeApp.GetDevTools() {
			saucerConf.DevTools = true
		}
	}

	// Encode the Saucer controller configuration for plugin startup.
	saucerCtrlConf, err := configset_proto.NewControllerConfig(configset.NewControllerConfig(1, saucerConf), false)
	if err != nil {
		return nil, err
	}

	// return result
	return &plugin_compiler_go.PreBuildHookResult{
		Config: &plugin_compiler_go.Config{
			ConfigSet: map[string]*configset_proto.ControllerConfig{
				"saucer": saucerCtrlConf,
			},
			GoPkgs: []string{
				basePkg + "/web/plugin/saucer",
			},
			WebPkgs: bldr_web_bundler.GetBldrDistWebPkgRefConfigs(),
		},
	}, nil
}

// buildBrowserShimManifest attempts to compile the web browser shim manifest once.
//
// TODO: replace the below code with a call to the js plugin compiler.
func (c *Controller) buildBrowserShimManifest(
	ctx context.Context,
	args *bldr_manifest_builder.BuildManifestArgs,
) (*bldr_manifest_builder.BuilderResult, error) {
	// Resolve the manifest metadata for the browser shim build.
	le := c.GetLogger()
	builderConf := args.GetBuilderConfig()
	meta, _, err := builderConf.GetManifestMeta().Resolve()
	if err != nil {
		return nil, err
	}

	// Prepare an empty distribution directory for the browser shim.
	outDistPath := filepath.Join(builderConf.GetWorkingPath(), "dist")
	if err := fsutil.CleanCreateDir(outDistPath); err != nil {
		return nil, err
	}

	// Resolve the JavaScript output settings for the browser build type.
	buildType := bldr_manifest.ToBuildType(meta.GetBuildType())
	jsMinification := builderConf.GetBuildPolicy().ResolveJsMinification(buildType)
	jsSourcemaps := builderConf.GetBuildPolicy().ResolveJsSourcemaps(buildType)

	// Build the browser plugin entrypoint in the distribution directory.
	outFilename := "web.mjs"
	outFile := filepath.Join(outDistPath, outFilename)
	err = web_plugin_browser_build.BuildWebPluginBrowserEntrypoint(
		ctx,
		le,
		builderConf.GetDistSourcePath(),
		outFile,
		jsMinification,
		jsSourcemaps,
	)
	if err != nil {
		return nil, err
	}

	// Open a World transaction for publishing the browser shim manifest.
	busEngine := world.NewBusEngine(ctx, c.GetBus(), builderConf.GetEngineId())
	tx, err := busEngine.NewTransaction(ctx, true)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()

	// Report that the browser plugin files are ready to bundle.
	le.Debug("bundling plugin files")

	// bundle dist and assets fs
	committedManifest, committedManifestRef, err := builderConf.CommitManifestWithPaths(
		ctx,
		le,
		tx,
		meta,
		outFilename,
		outDistPath,
		"",
	)
	if err != nil {
		return nil, err
	}

	// Publish the browser shim result with its startup validation inputs.
	le.Debug("plugin build complete")
	result := bldr_manifest_builder.NewBuilderResult(
		committedManifest,
		committedManifestRef,
		nil,
	)
	if err := addWebPluginStartupInputs(builderConf, c.GetConfig().GetNativeApp(), result); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	return result, nil
}

// GetSupportedPlatforms returns the base platform IDs this compiler supports.
func (c *Controller) GetSupportedPlatforms() []string {
	return []string{bldr_platform.PlatformID_DESKTOP, bldr_platform.PlatformID_WEB}
}

// addWebPluginStartupInputs adds web-plugin startup validation inputs.
func addWebPluginStartupInputs(
	builderConf *bldr_manifest_builder.BuilderConfig,
	nativeApp *NativeAppConfig,
	builderResult *bldr_manifest_builder.BuilderResult,
) error {
	// Record the environment values that affect web plugin startup.
	if builderResult.GetInputManifest() == nil {
		builderResult.InputManifest = bldr_manifest_builder.NewInputManifest(nil, nil)
	}
	inputManifest := builderResult.GetInputManifest()
	inputManifest.AddStartupInput(
		bldr_manifest_builder.NewEnvStartupInput(
			web_runtime.WebRendererEnvVar,
			os.Getenv(web_runtime.WebRendererEnvVar),
		),
	)
	inputManifest.AddStartupInput(
		bldr_manifest_builder.NewEnvStartupInput(
			SkipNativeWebRendererEnvVar,
			os.Getenv(SkipNativeWebRendererEnvVar),
		),
	)
	inputManifest.AddStartupInput(
		bldr_manifest_builder.NewEnvStartupInput(
			ElectronNoSandboxEnvVar,
			os.Getenv(ElectronNoSandboxEnvVar),
		),
	)
	inputManifest.AddStartupInput(
		bldr_manifest_builder.NewEnvStartupInput("BLDR_FROM_SOURCE", os.Getenv("BLDR_FROM_SOURCE")),
	)

	// Track existing manifest paths before adding package metadata inputs.
	seenPaths := make(map[string]struct{}, len(inputManifest.GetFiles()))
	for _, f := range inputManifest.GetFiles() {
		seenPaths[f.GetPath()] = struct{}{}
	}
	sourcePath := builderConf.GetSourcePath()
	appendWebPluginInputFile(inputManifest, seenPaths, sourcePath, false, "package.json")
	appendWebPluginInputFile(inputManifest, seenPaths, sourcePath, false, "bun.lock")
	if nativeApp != nil && nativeApp.GetIconPath() != "" {
		appendWebPluginInputFile(inputManifest, seenPaths, sourcePath, false, nativeApp.GetIconPath())
	}

	// Include distributed browser and renderer sources in startup validation.
	appendWebPluginInputDir(inputManifest, seenPaths, sourcePath, false, ".bldr/src/dist/deps")
	appendWebPluginInputDir(inputManifest, seenPaths, sourcePath, false, ".bldr/src/manifest")
	appendWebPluginInputDir(inputManifest, seenPaths, sourcePath, false, ".bldr/src/plugin")
	appendWebPluginInputDir(inputManifest, seenPaths, sourcePath, false, ".bldr/src/web/electron")
	appendWebPluginInputDir(inputManifest, seenPaths, sourcePath, false, ".bldr/src/web/entrypoint")
	appendWebPluginInputDir(inputManifest, seenPaths, sourcePath, false, ".bldr/src/web/plugin/browser")
	appendWebPluginInputDir(inputManifest, seenPaths, sourcePath, false, ".bldr/src/web/runtime/wasm")

	// Sort the startup validation records for deterministic manifest output.
	inputManifest.SortStartupInputs()
	inputManifest.SortFiles()
	return nil
}

// appendWebPluginInputDir appends all files from a source-relative directory.
func appendWebPluginInputDir(
	inputManifest *bldr_manifest_builder.InputManifest,
	seenPaths map[string]struct{},
	sourcePath string,
	startupOnly bool,
	relDir string,
) {
	absDir := filepath.Join(sourcePath, relDir)
	_ = filepath.Walk(absDir, func(currPath string, fileInfo os.FileInfo, err error) error {
		// Record each distinct source file discovered in the input directory.
		if err != nil || fileInfo == nil || fileInfo.IsDir() {
			return nil
		}
		relPath, relErr := filepath.Rel(sourcePath, currPath)
		if relErr != nil {
			return nil
		}
		if _, ok := seenPaths[relPath]; ok {
			return nil
		}
		seenPaths[relPath] = struct{}{}
		inputManifest.Files = append(inputManifest.Files, &bldr_manifest_builder.InputManifest_File{
			Path:        relPath,
			StartupOnly: startupOnly,
		})
		return nil
	})
}

// appendWebPluginInputFile appends a source-relative file input if it exists.
func appendWebPluginInputFile(
	inputManifest *bldr_manifest_builder.InputManifest,
	seenPaths map[string]struct{},
	sourcePath string,
	startupOnly bool,
	relPath string,
) {
	// Record the requested source file only when it exists and is new.
	if relPath == "" {
		return
	}
	if _, ok := seenPaths[relPath]; ok {
		return
	}
	absPath := filepath.Join(sourcePath, relPath)
	fileInfo, err := os.Stat(absPath)
	if err != nil || fileInfo.IsDir() {
		return
	}
	seenPaths[relPath] = struct{}{}
	inputManifest.Files = append(inputManifest.Files, &bldr_manifest_builder.InputManifest_File{
		Path:        relPath,
		StartupOnly: startupOnly,
	})
}

// _ is a type assertion
var (
	_ plugin_compiler_go.PreBuildHook  = (*Controller)(nil).BundleElectronHook
	_ plugin_compiler_go.PreBuildHook  = (*Controller)(nil).BundleSaucerHook
	_ bldr_manifest_builder.Controller = (*Controller)(nil)
)
