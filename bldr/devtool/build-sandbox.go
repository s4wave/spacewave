//go:build !js

package devtool

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/go-git/go-billy/v6/memfs"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/bldr/distpath"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	"github.com/s4wave/spacewave/bldr/manifest/builder/resultworld"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_platform "github.com/s4wave/spacewave/bldr/platform"
	bldr_project "github.com/s4wave/spacewave/bldr/project"
	bldr_project_controller "github.com/s4wave/spacewave/bldr/project/controller"
	bldr_sandbox "github.com/s4wave/spacewave/bldr/sandbox"
	"github.com/s4wave/spacewave/bldr/util/npm"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	"github.com/sirupsen/logrus"
)

// SandboxBuildOptions configures a single isolated `bldr build-sandbox` run
// reading `/workspace` and optional `/sdk` and writing a deterministic bundle
// to `/out` with zero external Space World access.
type SandboxBuildOptions struct {
	// WorkspaceDir is the absolute path of the read-only CoW workspace tree.
	WorkspaceDir string
	// SDKDir is the optional absolute path of a prepared read-only SDK tree.
	SDKDir string
	// OutDir is the absolute path of the dedicated output directory.
	OutDir string
	// ConfigPath is the project config path relative to WorkspaceDir.
	ConfigPath string
	// ManifestID is the single plugin manifest identifier to compile.
	ManifestID string
	// PlatformID is the target platform ID (`js` or `desktop/<os>/<arch>`).
	PlatformID string
	// BuildType selects development or production compilation.
	BuildType string
}

// BuildSandboxCommand constructs the `bldr build-sandbox` CLI subcommand.
func BuildSandboxCommand() *cli.Command {
	// Bind CLI flags to SandboxBuildOptions with canonical sandbox defaults.
	opts := SandboxBuildOptions{
		WorkspaceDir: bldr_sandbox.DefaultWorkspaceDir,
		SDKDir:       bldr_sandbox.DefaultSDKDir,
		OutDir:       bldr_sandbox.DefaultOutDir,
		ConfigPath:   "bldr.yaml",
		BuildType:    string(bldr_manifest.BuildType_DEV),
	}
	return &cli.Command{
		Name:  "build-sandbox",
		Usage: "compile one plugin manifest from /workspace into a deterministic /out bundle without Space World access",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "workspace",
				Usage:       "workspace directory holding the pinned plugin source",
				Value:       opts.WorkspaceDir,
				Destination: &opts.WorkspaceDir,
			},
			&cli.StringFlag{
				Name:        "sdk",
				Usage:       "optional read-only SDK directory",
				Value:       opts.SDKDir,
				Destination: &opts.SDKDir,
			},
			&cli.StringFlag{
				Name:        "out",
				Usage:       "dedicated output directory for bundle.pb, dist/, assets/, and build.log",
				Value:       opts.OutDir,
				Destination: &opts.OutDir,
			},
			&cli.StringFlag{
				Name:        "config",
				Usage:       "project configuration path relative to --workspace",
				Value:       opts.ConfigPath,
				Destination: &opts.ConfigPath,
			},
			&cli.StringFlag{
				Name:        "manifest-id",
				Usage:       "target plugin manifest ID to build",
				Required:    true,
				Destination: &opts.ManifestID,
			},
			&cli.StringFlag{
				Name:        "platform-id",
				Usage:       "target platform ID (js or desktop/<os>/<arch>)",
				Required:    true,
				Destination: &opts.PlatformID,
			},
			&cli.StringFlag{
				Name:        "build-type",
				Usage:       "build type (development or production)",
				Value:       opts.BuildType,
				Destination: &opts.BuildType,
			},
		},
		Action: func(c *cli.Context) error {
			// Configure stderr logging and execute the isolated sandbox build.
			log := logrus.New()
			log.SetOutput(os.Stderr)
			log.SetLevel(logrus.InfoLevel)
			_, err := RunSandboxBuild(c.Context, logrus.NewEntry(log), opts)
			return err
		},
	}
}

// RunSandboxBuild executes an isolated single-manifest build inside
// opts.WorkspaceDir using only a local ephemeral devtool state directory and
// writes the verified deterministic bundle into opts.OutDir.
func RunSandboxBuild(
	ctx context.Context,
	le *logrus.Entry,
	opts SandboxBuildOptions,
) (*bldr_sandbox.SandboxBuildBundle, error) {
	// Normalize and validate all invocation arguments before touching disk.
	opts, err := validateSandboxBuildOptions(opts)
	if err != nil {
		return nil, err
	}

	// Capture bounded structured logs while keeping stderr diagnostics visible.
	limits := (bldr_sandbox.BundleLimits{}).Effective()
	collector := newSandboxLogHook(limits.MaxLogEntries, limits.MaxLogMessageBytes)
	buildLogger := logrus.New()
	buildLogger.SetOutput(os.Stderr)
	if le != nil && le.Logger != nil {
		buildLogger.SetLevel(le.Logger.GetLevel())
	}
	buildLogger.AddHook(collector)
	buildLe := logrus.NewEntry(buildLogger)
	buildLe.Infof("sandbox build starting: manifest=%s platform=%s config=%s", opts.ManifestID, opts.PlatformID, opts.ConfigPath)

	// Start a purely local ephemeral devtool bus inside the CoW workspace with
	// zero external Space World connection.
	stateRoot := filepath.Join(opts.WorkspaceDir, ".bldr")
	if err := os.MkdirAll(stateRoot, 0o755); err != nil {
		return nil, errors.Wrap(err, "create sandbox state dir")
	}
	buildBus, err := BuildDevtoolBus(ctx, buildLe, opts.WorkspaceDir, stateRoot, false, nil)
	if err != nil {
		return nil, errors.Wrap(err, "start ephemeral devtool bus")
	}
	defer buildBus.Release()

	// Wire the optional read-only /sdk mount into the ephemeral state root.
	if err := attachSandboxSDK(ctx, buildLe, opts.WorkspaceDir, stateRoot, opts.SDKDir, opts.PlatformID); err != nil {
		return nil, errors.Wrap(err, "attach sandbox sdk")
	}

	// Route the project's "space" remote to the local ephemeral devtool World.
	localRemote := &bldr_project.RemoteConfig{
		EngineId:       buildBus.worldEngineID,
		PeerId:         buildBus.peerID.String(),
		ObjectKey:      buildBus.pluginHostObjectKey,
		LinkObjectKeys: []string{buildBus.pluginHostObjectKey},
	}
	watcher, projectRef, err := buildBus.StartProjectControllerWithRemote(
		ctx,
		opts.WorkspaceDir,
		opts.ConfigPath,
		"space",
		localRemote,
		"",
	)
	if err != nil {
		return nil, errors.Wrap(err, "start sandbox project controller")
	}
	defer projectRef.Release()
	compiler, err := watcher.WaitProjectController(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "wait sandbox project controller")
	}

	// Compile the single requested manifest and platform inside the sandbox.
	refs, keys, err := compiler.BuildManifestBuilderConfigs(ctx, []*bldr_project_controller.ManifestBuilderConfig{
		bldr_project_controller.NewManifestBuilderConfig(opts.ManifestID, opts.BuildType, opts.PlatformID, "space"),
	})
	if err != nil {
		return nil, errors.Wrap(err, "compile plugin manifest in sandbox")
	}
	if len(refs) != 1 || len(keys) != 1 {
		return nil, errors.Errorf("sandbox compiler produced %d manifests, want 1", len(refs))
	}
	if got := refs[0].GetMeta().GetManifestId(); got != opts.ManifestID {
		return nil, errors.Errorf("sandbox compiler built manifest %q, want %q", got, opts.ManifestID)
	}
	if got := refs[0].GetMeta().GetPlatformId(); got != opts.PlatformID {
		return nil, errors.Errorf("sandbox compiler built platform %q, want %q", got, opts.PlatformID)
	}

	// Check out the compiled manifest's dist and assets trees into memory and
	// read its InputManifest from the local ephemeral World.
	distFS := memfs.New()
	assetsFS := memfs.New()
	builtManifest, err := bldr_manifest_world.CheckoutManifestToBilly(
		ctx,
		buildLe,
		buildBus.worldState.AccessWorldState,
		refs[0].GetManifestRef(),
		distFS,
		assetsFS,
		unixfs_sync.DeleteMode_DeleteMode_NONE,
		nil,
		nil,
	)
	if err != nil {
		return nil, errors.Wrap(err, "checkout built manifest from ephemeral world")
	}
	var inputManifest *bldr_manifest_builder.InputManifest
	if buildRes, _, lookupErr := resultworld.LookupManifestBuildResult(ctx, buildBus.worldState, keys[0]); lookupErr == nil && buildRes != nil {
		inputManifest = filterWorkspaceInputManifest(buildRes.GetInputManifest())
	}

	// Emit the deterministic bundle, file trees, and logs into opts.OutDir.
	buildLe.Infof("sandbox build succeeded: manifest=%s platform=%s entrypoint=%s", opts.ManifestID, opts.PlatformID, builtManifest.GetEntrypoint())
	return bldr_sandbox.WriteBundle(
		ctx,
		opts.OutDir,
		builtManifest,
		inputManifest,
		distFS,
		assetsFS,
		collector.Snapshot(),
	)
}

// validateSandboxBuildOptions fills defaults and rejects invalid paths,
// manifest IDs, platform IDs, or build types.
func validateSandboxBuildOptions(opts SandboxBuildOptions) (SandboxBuildOptions, error) {
	// Default canonical mount paths and config path when omitted.
	if strings.TrimSpace(opts.WorkspaceDir) == "" {
		opts.WorkspaceDir = bldr_sandbox.DefaultWorkspaceDir
	}
	if strings.TrimSpace(opts.OutDir) == "" {
		opts.OutDir = bldr_sandbox.DefaultOutDir
	}
	if strings.TrimSpace(opts.ConfigPath) == "" {
		opts.ConfigPath = "bldr.yaml"
	}
	if strings.TrimSpace(opts.BuildType) == "" {
		opts.BuildType = string(bldr_manifest.BuildType_DEV)
	}

	// Validate absolute directory paths and relative config path.
	opts.WorkspaceDir = filepath.Clean(opts.WorkspaceDir)
	opts.OutDir = filepath.Clean(opts.OutDir)
	if !filepath.IsAbs(opts.WorkspaceDir) {
		return opts, errors.Errorf("workspace directory must be absolute: %q", opts.WorkspaceDir)
	}
	if !filepath.IsAbs(opts.OutDir) {
		return opts, errors.Errorf("out directory must be absolute: %q", opts.OutDir)
	}
	if opts.SDKDir != "" {
		opts.SDKDir = filepath.Clean(opts.SDKDir)
		if !filepath.IsAbs(opts.SDKDir) {
			return opts, errors.Errorf("sdk directory must be absolute: %q", opts.SDKDir)
		}
	}
	if !fs.ValidPath(opts.ConfigPath) {
		return opts, errors.Errorf("config path must be relative to workspace: %q", opts.ConfigPath)
	}

	// Validate manifest identity, platform ID, and build type.
	if err := bldr_manifest.ValidateManifestID(opts.ManifestID, false); err != nil {
		return opts, err
	}
	if opts.PlatformID != bldr_platform.PlatformID_JS {
		if _, err := bldr_platform.ParseNativePlatform(opts.PlatformID); err != nil {
			return opts, errors.Wrap(err, "invalid platform id")
		}
	}
	if err := bldr_manifest.BuildType(opts.BuildType).Validate(false); err != nil {
		return opts, err
	}
	return opts, nil
}

// attachSandboxSDK symlinks a read-only /sdk tree into the ephemeral .bldr
// state root and resolves SDK and workspace node_modules offline from mounted
// devcache volumes when preinstalled node_modules are not baked into /sdk.
func attachSandboxSDK(ctx context.Context, le *logrus.Entry, workspaceDir, stateRoot, sdkDir, platformID string) error {
	// Skip when no SDK directory is configured or mounted.
	if sdkDir == "" {
		return nil
	}
	info, err := os.Stat(sdkDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !info.IsDir() {
		return errors.Errorf("sdk path %q is not a directory", sdkDir)
	}

	// Point .bldr/src at the mounted read-only SDK tree when empty or absent.
	srcLink := filepath.Join(stateRoot, "src")
	if err := replaceEmptyDirWithSymlink(srcLink, sdkDir); err != nil {
		return err
	}

	// Expose preinstalled SDK node_modules directly when baked into /sdk.
	sdkNodeModules := filepath.Join(sdkDir, "node_modules")
	wsNodeModules := filepath.Join(workspaceDir, "node_modules")
	if nmInfo, err := os.Stat(sdkNodeModules); err == nil && nmInfo.IsDir() {
		if err := ensureSymlinkIfMissing(filepath.Join(stateRoot, "node_modules"), sdkNodeModules); err != nil {
			return err
		}
		projectNodeModules := filepath.Join(sdkDir, "project-deps", "node_modules")
		target := sdkNodeModules
		if pInfo, pErr := os.Stat(projectNodeModules); pErr == nil && pInfo.IsDir() {
			target = projectNodeModules
		}
		return ensureSymlinkIfMissing(wsNodeModules, target)
	}

	// Resolve JS SDK and project dependencies offline via BLDR_SHARED_INSTALL_CACHE
	// and BUN_INSTALL_CACHE_DIR when /sdk carries source files only.
	if platformID != bldr_platform.PlatformID_JS {
		return nil
	}
	sdkDepsPkg := distpath.Resolve(sdkDir, "dist", "deps", "package.json")
	if _, err := os.Stat(sdkDepsPkg); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	sdkInstall, err := npm.EnsureSharedBunInstall(ctx, le, stateRoot, sdkDepsPkg, filepath.Join(stateRoot, "deps"))
	if err != nil {
		return errors.Wrap(err, "install carried sdk dependencies")
	}
	sdkModules := filepath.Join(sdkInstall, "node_modules")
	if err := ensureSymlinkIfMissing(filepath.Join(stateRoot, "node_modules"), sdkModules); err != nil {
		return err
	}

	// Link /sdk/node_modules when /sdk is a writable CoW mount; ignore read-only errors.
	_ = ensureSymlinkIfMissing(sdkNodeModules, sdkModules)

	// Resolve workspace package.json dependencies when present, else share SDK modules.
	wsTarget := sdkModules
	projectPkg := filepath.Join(workspaceDir, "package.json")
	if _, err := os.Stat(projectPkg); err == nil {
		projectInstall, err := npm.EnsureSharedBunInstall(ctx, le, stateRoot, projectPkg, filepath.Join(stateRoot, "project-deps"))
		if err != nil {
			return errors.Wrap(err, "install workspace dependencies")
		}
		wsTarget = filepath.Join(projectInstall, "node_modules")
	} else if !os.IsNotExist(err) {
		return err
	}
	return ensureSymlinkIfMissing(wsNodeModules, wsTarget)
}

// replaceEmptyDirWithSymlink replaces linkPath with a symlink to target if
// linkPath does not exist or is an empty directory.
func replaceEmptyDirWithSymlink(linkPath, target string) error {
	// Keep existing non-empty directories or symlinks untouched.
	info, err := os.Lstat(linkPath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil
		}
		entries, readErr := os.ReadDir(linkPath)
		if readErr != nil || len(entries) != 0 {
			return readErr
		}
		if err := os.Remove(linkPath); err != nil {
			return err
		}
	}

	// Create the symlink to the mounted read-only SDK tree.
	return os.Symlink(target, linkPath)
}

// ensureSymlinkIfMissing creates a symlink at linkPath pointing to target when
// linkPath does not already exist.
func ensureSymlinkIfMissing(linkPath, target string) error {
	_, err := os.Lstat(linkPath)
	if err == nil {
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	return os.Symlink(target, linkPath)
}

// filterWorkspaceInputManifest retains only clean workspace-relative file
// inputs and valid deduplicated startup inputs, omitting sandbox toolchain and
// cache paths outside /workspace.
func filterWorkspaceInputManifest(in *bldr_manifest_builder.InputManifest) *bldr_manifest_builder.InputManifest {
	// Return nil when the compiler did not emit an InputManifest.
	if in == nil {
		return nil
	}

	// Keep only deduplicated workspace-relative file paths.
	out := &bldr_manifest_builder.InputManifest{
		Metadata: slices.Clone(in.GetMetadata()),
	}
	seenFiles := make(map[string]struct{}, len(in.GetFiles()))
	for _, f := range in.GetFiles() {
		if f == nil {
			continue
		}
		normPath, err := bldr_sandbox.NormalizeRelativePath(f.GetPath())
		if err != nil {
			continue
		}
		if _, dup := seenFiles[normPath]; dup {
			continue
		}
		seenFiles[normPath] = struct{}{}
		cloned := f.CloneVT()
		cloned.Path = normPath
		out.Files = append(out.Files, cloned)
	}

	// Keep only valid, deduplicated startup inputs.
	type startupKey struct {
		kind bldr_manifest_builder.InputManifest_StartupInputKind
		key  string
	}
	seenStartup := make(map[startupKey]struct{}, len(in.GetStartupInputs()))
	for _, si := range in.GetStartupInputs() {
		if si == nil || si.GetKind() == bldr_manifest_builder.InputManifest_StartupInputKind_UNKNOWN || si.GetKey() == "" {
			continue
		}
		k := startupKey{kind: si.GetKind(), key: si.GetKey()}
		if _, dup := seenStartup[k]; dup {
			continue
		}
		seenStartup[k] = struct{}{}
		out.StartupInputs = append(out.StartupInputs, si.CloneVT())
	}
	return out
}
