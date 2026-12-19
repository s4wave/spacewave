// Package forge_lib_skiffos_kconfig implements an unregistered trusted-local
// Forge execution controller fixture for native pinned Buildroot and Linux
// Kconfig solving.
//
// SECURITY BOUNDARY: This controller reads host SkiffDir and executes native
// host Kconfig binaries directly. It MUST NOT be registered on production
// Forge workers, compose_native, or network-exposed buses until execution is
// confined inside forge/lib/sandbox with verified pinned input trees and
// Worker-local trusted scratch directories.
package forge_lib_skiffos_kconfig

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	forge_lib_util_inputfs "github.com/s4wave/spacewave/forge/lib/util/inputfs"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_kconfig_native "github.com/s4wave/spacewave/os/kconfig/native"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	os_workspace_authoring "github.com/s4wave/spacewave/os/workspace/authoring"
	"github.com/sirupsen/logrus"
)

// Version is the semantic version of this Forge execution controller.
var Version = controller.MustParseVersion("0.0.1")

// ControllerID identifies the native SkiffOS Kconfig Forge Step.
const ControllerID = "forge/lib/skiffos/kconfig"

const (
	// OutputResolution carries the protobuf-encoded os.workspace.SolveResolved blob.
	OutputResolution = "resolution"
	// OutputBuildrootCatalog carries the protobuf-encoded Buildroot DomainCatalog blob.
	OutputBuildrootCatalog = "buildroot_catalog"
	// OutputLinuxCatalog carries the protobuf-encoded Linux DomainCatalog blob.
	OutputLinuxCatalog = "linux_catalog"
	// OutputFragments carries the UnixFS directory of generated minimal override fragments.
	OutputFragments = "fragments"
)

// Controller executes one pinned native Kconfig solve Step inside an isolated
// scratch directory without modifying its read-only SkiffOS source checkout.
type Controller struct {
	// le logs Forge Step lifecycle events.
	le *logrus.Entry
	// conf configures the pinned source paths, layers, and Kconfig edits.
	conf *Config
	// engine overrides the default NativeEngine in tests.
	engine os_kconfig.Engine
	// inputVals holds optional Step inputs (extra_config_inputs, overrides).
	inputVals forge_target.InputMap
	// handle supplies Execution logging, storage access, and output publishing.
	handle forge_target.ExecControllerHandle
}

// NewController constructs a native SkiffOS Kconfig Forge execution controller.
func NewController(le *logrus.Entry, conf *Config) *Controller {
	return &Controller{
		le:     le,
		conf:   conf,
		engine: os_kconfig_native.NewNativeEngine(),
	}
}

// NewControllerWithEngine constructs a Controller using an explicit Kconfig
// Engine implementation, intended for deterministic unit tests.
func NewControllerWithEngine(le *logrus.Entry, conf *Config, engine os_kconfig.Engine) *Controller {
	return &Controller{
		le:     le,
		conf:   conf,
		engine: engine,
	}
}

// GetControllerInfo returns controller metadata for ControllerBus registration.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(ControllerID, Version, "SkiffOS native Kconfig solver controller")
}

// InitForgeExecController binds inputs and the Execution handle and validates conf.
func (c *Controller) InitForgeExecController(
	ctx context.Context,
	inputVals forge_target.InputMap,
	handle forge_target.ExecControllerHandle,
) error {
	c.inputVals, c.handle = inputVals, handle
	return c.conf.Validate()
}

// Execute resolves SkiffOS layers, runs native Buildroot and/or Linux Kconfig
// evaluation inside a private per-invocation temp directory under ScratchDir,
// writes minimal override fragments, and publishes verified protobuf and
// UnixFS outputs to the Task's World.
func (c *Controller) Execute(ctx context.Context) error {
	// Allocate a private per-invocation temp directory under ScratchDir and
	// clean only that owned subtree on return (never RemoveAll on ScratchDir).
	scratchParent := c.conf.GetScratchDir()
	if err := os.MkdirAll(scratchParent, 0o755); err != nil {
		return errors.Wrap(err, "create scratch parent dir")
	}
	runDir, err := os.MkdirTemp(scratchParent, "skiffos-kconfig-run-*")
	if err != nil {
		return errors.Wrap(err, "create private run scratch dir")
	}
	defer func() { _ = os.RemoveAll(runDir) }()

	// Check out any declared extra_config_inputs into runDir/inputs.
	extraDirs, err := c.checkoutExtraConfigs(ctx, filepath.Join(runDir, "inputs"))
	if err != nil {
		return err
	}

	// Build an authoring controller backed by the configured Kconfig engine.
	wsName := strings.TrimSpace(c.conf.GetWorkspace())
	if wsName == "" {
		wsName = "default"
	}
	authCtrl := os_workspace_authoring.NewAuthoringController(
		c.le,
		c.engine,
		os_workspace_authoring.ControllerOptions{
			ScratchRoot:     filepath.Join(runDir, "kconfig"),
			LinuxSourceDir:  c.conf.GetLinuxSourceDir(),
			LinuxTarballDir: c.conf.GetLinuxTarballDir(),
		},
	)

	// Import the pinned SkiffOS tree read-only and seed any saved override fragments.
	const wsKey = "forge/kconfig-step"
	imp, err := authCtrl.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey:       wsKey,
		SourceRoot:         c.conf.GetSkiffDir(),
		SkiffConfig:        slices.Clone(c.conf.GetConfigs()),
		SkiffWorkspaceName: wsName,
		ExtraConfigRoots:   extraDirs,
	})
	if err != nil {
		_ = c.handle.WriteLog(ctx, "error", "import skiffos project failed: "+err.Error())
		return err
	}
	ws := imp.GetState().GetWorkspace().CloneVT()
	for _, frag := range c.conf.GetOverrideFragments() {
		ws.SetOverrideFragment(frag.GetPath(), frag.GetContent())
	}

	// Resolve the requested Kconfig domains against the pinned sources.
	draftRev := c.conf.GetDraftRevision()
	if draftRev == 0 {
		draftRev = 1
	}
	resResp, err := authCtrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:  wsKey,
		DraftRevision: draftRev,
		Workspace:     ws,
		Edits:         c.conf.GetEdits(),
		Domains:       c.conf.GetDomains(),
	})
	if err != nil {
		_ = c.handle.WriteLog(ctx, "error", "resolve kconfig failed: "+err.Error())
		return err
	}

	// Refuse failed, conflicted, or non-resolved states with actionable Execution logs.
	solveState := resResp.GetSolveState()
	if failed := solveState.GetFailed(); failed != nil {
		_ = c.handle.WriteLog(ctx, "error", "native kconfig solve failed: "+failed.GetMessage())
		return errors.New(failed.GetMessage())
	}
	if conflict := solveState.GetConflict(); conflict != nil {
		msg := formatConflictSummary(conflict)
		_ = c.handle.WriteLog(ctx, "error", "kconfig solve blocked: "+msg)
		return errors.New(msg)
	}
	resolved := solveState.GetResolved()
	if resolved == nil {
		return errors.New("native kconfig solve did not reach resolved state")
	}

	// Publish the protobuf resolution, optional catalogs, and minimal fragments directory.
	outputs, err := c.buildOutputs(ctx, authCtrl, wsKey, resolved, filepath.Join(runDir, "out-fragments"))
	if err != nil {
		return err
	}
	_ = c.handle.WriteLog(ctx, "info", "native kconfig solve verified cleanly")
	return c.handle.SetOutputs(ctx, outputs, true)
}

// checkoutExtraConfigs writes each declared extra_config_inputs directory into dir.
func (c *Controller) checkoutExtraConfigs(ctx context.Context, dir string) ([]string, error) {
	// Skip checkout when no extra config inputs were declared.
	names := c.conf.GetExtraConfigInputs()
	if len(names) == 0 {
		return nil, nil
	}

	// Deduplicate input names and materialize each UnixFS tree under dir.
	sorted := slices.Clone(names)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	if err := forge_lib_util_inputfs.CheckoutAll(ctx, c.handle, c.inputVals, dir, sorted); err != nil {
		return nil, err
	}

	// Preserve declared precedence order in the returned directory slice.
	out := make([]string, len(names))
	for i, name := range names {
		out[i] = filepath.Join(dir, name)
	}
	return out, nil
}

// buildOutputs encodes resolved, optional catalogs, and minimal fragments into
// Forge Value outputs.
func (c *Controller) buildOutputs(
	ctx context.Context,
	authCtrl *os_workspace_authoring.AuthoringController,
	wsKey string,
	resolved *os_workspace.SolveResolved,
	fragDir string,
) (forge_value.ValueSlice, error) {
	// Store the serialized SolveResolved protobuf blob.
	resBytes, err := resolved.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal solve resolution")
	}
	resVal, err := forge_target.StoreBlobValueFromBytes(ctx, c.handle, resBytes)
	if err != nil {
		return nil, errors.Wrap(err, "store solve resolution")
	}
	resVal.Name = OutputResolution
	outputs := forge_value.ValueSlice{resVal}

	// Write minimal override fragments into a fresh owned subdirectory under fragDir.
	if err := os.MkdirAll(fragDir, 0o755); err != nil {
		return nil, err
	}
	if err := writeDomainFragment(fragDir, "buildroot/override", resolved.GetBuildroot()); err != nil {
		return nil, err
	}
	if err := writeDomainFragment(fragDir, "kernel/override", resolved.GetLinux()); err != nil {
		return nil, err
	}
	fragRoot, err := forge_lib_util_inputfs.StoreDir(ctx, c.handle, fragDir)
	if err != nil {
		return nil, errors.Wrap(err, "store minimal fragments")
	}
	outputs = append(outputs, forge_value.NewValueWithBlockRef(OutputFragments, fragRoot))

	// Optionally emit full Buildroot and Linux DomainCatalog blobs.
	if c.conf.GetIncludeCatalog() {
		domains := c.conf.GetDomains()
		if len(domains) == 0 {
			domains = []os_kconfig.KconfigDomain{
				os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
				os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
			}
		}
		for _, domain := range domains {
			catResp, cerr := authCtrl.GetCatalog(ctx, &os_workspace.GetCatalogRequest{
				WorkspaceKey: wsKey,
				Domain:       domain,
			})
			if cerr != nil {
				return nil, errors.Wrapf(cerr, "get %s catalog", domain.String())
			}
			catBytes, merr := catResp.GetCatalog().MarshalVT()
			if merr != nil {
				return nil, merr
			}
			catVal, serr := forge_target.StoreBlobValueFromBytes(ctx, c.handle, catBytes)
			if serr != nil {
				return nil, serr
			}
			if domain == os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT {
				catVal.Name = OutputBuildrootCatalog
			} else {
				catVal.Name = OutputLinuxCatalog
			}
			outputs = append(outputs, catVal)
		}
	}
	return outputs, nil
}

// HandleDirective handles ControllerBus directives (none for Forge exec controllers).
func (c *Controller) HandleDirective(ctx context.Context, inst directive.Instance) ([]directive.Resolver, error) {
	return nil, nil
}

// Close releases controller resources.
func (c *Controller) Close() error {
	return nil
}

// writeDomainFragment writes a domain's minimal override fragment inside fragDir
// when non-empty.
func writeDomainFragment(fragDir, defaultRel string, res *os_kconfig.DomainResolution) error {
	// Skip writing empty override fragments.
	if res.SizeVT() == 0 || strings.TrimSpace(res.GetMinimalFragment()) == "" {
		return nil
	}

	// Create parent directories and write the minimal fragment file.
	rel := strings.TrimSpace(res.GetFragmentTargetPath())
	if rel == "" {
		rel = defaultRel
	}
	full := filepath.Join(fragDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	return os.WriteFile(full, []byte(res.GetMinimalFragment()), 0o644)
}

// formatConflictSummary summarizes blocking conflict diagnostics in one line.
func formatConflictSummary(conflict *os_workspace.SolveConflict) string {
	parts := make([]string, 0, len(conflict.GetDiagnostics()))
	for _, d := range conflict.GetDiagnostics() {
		if msg := strings.TrimSpace(d.GetMessage()); msg != "" {
			parts = append(parts, msg)
		}
	}
	if len(parts) == 0 {
		return "kconfig solve conflict"
	}
	return strings.Join(parts, "; ")
}

// _ is a type assertion.
var _ forge_target.ExecController = (*Controller)(nil)
