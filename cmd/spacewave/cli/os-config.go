//go:build !js

package spacewave_cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	sdk_engine "github.com/s4wave/spacewave/sdk/world/engine"
	"sigs.k8s.io/yaml"
)

// resolveDraft invokes WorkspaceAuthoringService.ResolveDraft on h.
func (h *osHostConnection) resolveDraft(
	ctx context.Context,
	req *os_workspace.ResolveDraftRequest,
) (*os_workspace.ResolveDraftResponse, error) {
	return h.authoring.ResolveDraft(ctx, req)
}

// saveDraft invokes WorkspaceAuthoringService.SaveDraft on h.
func (h *osHostConnection) saveDraft(
	ctx context.Context,
	req *os_workspace.SaveDraftRequest,
) (*os_workspace.SaveDraftResponse, error) {
	return h.authoring.SaveDraft(ctx, req)
}

// streamCatalog opens WorkspaceAuthoringService.StreamCatalog on h.
func (h *osHostConnection) streamCatalog(
	ctx context.Context,
	req *os_workspace.GetCatalogRequest,
) (os_workspace.SRPCWorkspaceAuthoringService_StreamCatalogClient, error) {
	return h.authoring.StreamCatalog(ctx, req)
}

// newOSConfigCommand builds the spacewave os config subcommand group for
// workspace discovery, Kconfig catalog search, draft diffing, editing, revert,
// and saving through WorkspaceAuthoringService on the remote OS Host.
func newOSConfigCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	// Assemble config subcommands with show as the default action.
	return &cli.Command{
		Name:  "config",
		Usage: "inspect, search, diff, edit, revert, and save OS workspace configuration",
		Flags: slices.Clone(flags),
		Action: func(c *cli.Context) error {
			return runOSConfigShow(c, common)
		},
		Subcommands: []*cli.Command{
			newOSConfigShowCommand(common, slices.Clone(flags)),
			newOSConfigSearchCommand(common, slices.Clone(flags)),
			newOSConfigDiffCommand(common, slices.Clone(flags)),
			newOSConfigSetCommand(common, slices.Clone(flags)),
			newOSConfigRevertCommand(common, slices.Clone(flags)),
			newOSConfigCloneCommand(common, slices.Clone(flags)),
		},
	}
}

// newOSConfigShowCommand builds spacewave os config show.
func newOSConfigShowCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	return &cli.Command{
		Name:  "show",
		Usage: "show saved workspace layers, pins, downloads mode, and override fragments",
		Flags: flags,
		Action: func(c *cli.Context) error {
			return runOSConfigShow(c, common)
		},
	}
}

// newOSConfigSearchCommand builds spacewave os config search.
func newOSConfigSearchCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	// Configure Kconfig domain and result limit flags.
	var (
		domainStr string
		limit     int
	)
	return &cli.Command{
		Name:      "search",
		Aliases:   []string{"catalog"},
		Usage:     "search Buildroot or Linux Kconfig symbols from the remote OS Host",
		ArgsUsage: "[<query>]",
		Flags: append(flags,
			&cli.StringFlag{
				Name:        "domain",
				Usage:       "Kconfig domain to search (buildroot or linux)",
				Value:       "buildroot",
				Destination: &domainStr,
			},
			&cli.IntFlag{
				Name:        "limit",
				Usage:       "maximum number of matching symbols to print",
				Value:       40,
				Destination: &limit,
			},
		),
		Action: func(c *cli.Context) error {
			return runOSConfigSearch(c, common, domainStr, strings.TrimSpace(c.Args().First()), limit)
		},
	}
}

// newOSConfigDiffCommand builds spacewave os config diff.
func newOSConfigDiffCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	// Reuse the edit flag set in dry-run (no-save) diff mode.
	var opts osConfigEditOptions
	return &cli.Command{
		Name:  "diff",
		Usage: "preview resolved Kconfig and workspace diffs without saving",
		Flags: append(flags, buildOSConfigEditFlags(&opts, false)...),
		Action: func(c *cli.Context) error {
			opts.save = false
			return runOSConfigEdit(c, common, opts)
		},
	}
}

// newOSConfigSetCommand builds spacewave os config set.
func newOSConfigSetCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	// Configure edit, downloads mode, board, and save flags.
	var opts osConfigEditOptions
	return &cli.Command{
		Name:    "set",
		Aliases: []string{"edit"},
		Usage:   "resolve workspace or Kconfig edits and optionally save to the Space World",
		Flags:   append(flags, buildOSConfigEditFlags(&opts, true)...),
		Action: func(c *cli.Context) error {
			return runOSConfigEdit(c, common, opts)
		},
	}
}

// newOSConfigRevertCommand builds spacewave os config revert.
func newOSConfigRevertCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	return &cli.Command{
		Name:  "revert",
		Usage: "discard draft overrides and verify the committed workspace revision",
		Flags: flags,
		Action: func(c *cli.Context) error {
			return runOSConfigRevert(c, common)
		},
	}
}

// newOSConfigCloneCommand builds spacewave os config clone for creating disposable workspaces.
func newOSConfigCloneCommand(common *osCommonArgs, flags []cli.Flag) *cli.Command {
	var (
		name              string
		downloadsMode     string
		downloadsCacheKey string
		overrideFiles     cli.StringSlice
	)
	return &cli.Command{
		Name:      "clone",
		Usage:     "clone an existing OS workspace into a new disposable workspace object",
		ArgsUsage: "<src-workspace-key> <dst-workspace-key>",
		Flags: append(flags,
			&cli.StringFlag{
				Name:        "name",
				Usage:       "display name for the cloned workspace",
				Destination: &name,
			},
			&cli.StringFlag{
				Name:        "downloads-mode",
				Usage:       "override downloads mode on the clone (shared or fixed)",
				Destination: &downloadsMode,
			},
			&cli.StringFlag{
				Name:        "downloads-cache-key",
				Usage:       "explicit Space UnixFS downloads cache key for shared mode",
				Destination: &downloadsCacheKey,
			},
			&cli.StringSliceFlag{
				Name:        "add-override-file",
				Usage:       "attach a workspace override fragment (PATH=LOCAL_FILE, repeatable)",
				Destination: &overrideFiles,
			},
		),
		Action: func(c *cli.Context) error {
			src := strings.TrimSpace(c.Args().Get(0))
			dst := strings.TrimSpace(c.Args().Get(1))
			return runOSConfigClone(c, common, src, dst, name, downloadsMode, downloadsCacheKey, overrideFiles.Value())
		},
	}
}

// runOSConfigClone copies srcKey into a brand-new disposable workspace at dstKey.
func runOSConfigClone(
	c *cli.Context,
	common *osCommonArgs,
	srcKey, dstKey, name, downloadsMode, downloadsCacheKey string,
	overrideFiles []string,
) error {
	// Validate arguments and connect to the Space World.
	if srcKey == "" || dstKey == "" || srcKey == dstKey {
		return errors.New("usage: spacewave os config clone <src-workspace-key> <dst-workspace-key>")
	}
	if !strings.HasPrefix(dstKey, "os/workspace/") {
		return errors.Errorf("destination key %q must start with os/workspace/", dstKey)
	}
	var extraFrags []*os_workspace.WorkspaceOverrideFragment
	for _, spec := range overrideFiles {
		relPath, localPath, ok := strings.Cut(strings.TrimSpace(spec), "=")
		if !ok || strings.TrimSpace(relPath) == "" || strings.TrimSpace(localPath) == "" {
			return errors.Errorf("invalid --add-override-file %q (expected PATH=LOCAL_FILE)", spec)
		}
		raw, rerr := os.ReadFile(strings.TrimSpace(localPath)) //nolint:gosec // explicit user-supplied CLI path
		if rerr != nil {
			return errors.Wrapf(rerr, "read override file %q", localPath)
		}
		extraFrags = append(extraFrags, &os_workspace.WorkspaceOverrideFragment{
			Path:    strings.TrimSpace(relPath),
			Content: string(raw),
		})
	}
	host, err := connectOSHost(c, common)
	if err != nil {
		return err
	}
	defer host.release()

	// Clone inside one atomic World write transaction without touching srcKey.
	var clonedRev uint64
	err = world.ExecTransaction(c.Context, host.mount.Engine, true, func(txCtx context.Context, ws world.WorldState) error {
		// Refuse overwriting an existing workspace object.
		exists, herr := ws.HasObject(txCtx, dstKey)
		if herr != nil {
			return herr
		}
		if exists {
			return errors.Errorf("workspace %q already exists", dstKey)
		}

		// Load source workspace and apply requested clone overrides.
		srcObj, lerr := world.LookupObjectBody[os_workspace.SkiffOSWorkspace](txCtx, ws, srcKey)
		if lerr != nil {
			return errors.Wrapf(lerr, "read source workspace %q", srcKey)
		}
		cloned := buildClonedWorkspace(srcObj, name, downloadsMode, downloadsCacheKey, extraFrags)
		clonedRev = cloned.GetDraftRevision()

		// Persist the new disposable workspace and set its World object type.
		obj, _, cerr := world.CreateWorldObject(txCtx, ws, dstKey, func(b *block.Cursor) error {
			b.SetBlock(cloned, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if cerr != nil {
			return cerr
		}
		return world_types.SetObjectType(txCtx, ws, dstKey, os_workspace.SkiffOSWorkspaceTypeID)
	})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(os.Stdout, "Cloned %s -> %s (rev %d)\n", srcKey, dstKey, clonedRev)
	return err
}

// buildClonedWorkspace returns a cloned SkiffOSWorkspace with optional name,
// downloads mode/cache key, and extra override fragments applied.
func buildClonedWorkspace(
	srcObj *os_workspace.SkiffOSWorkspace,
	name, downloadsMode, downloadsCacheKey string,
	extraFrags []*os_workspace.WorkspaceOverrideFragment,
) *os_workspace.SkiffOSWorkspace {
	// Clone the source proto and apply display name and downloads mode overrides.
	cloned := srcObj.CloneVT()
	if strings.TrimSpace(name) != "" {
		cloned.Name = strings.TrimSpace(name)
	}
	switch strings.ToLower(strings.TrimSpace(downloadsMode)) {
	case "shared", "shared_cache":
		cloned.DownloadsMode = os_workspace.DownloadsMode_DOWNLOADS_MODE_SHARED_CACHE
		cloned.DownloadsSourceKey = ""
		cloned.DownloadsRevision = ""
		if strings.TrimSpace(downloadsCacheKey) != "" {
			cloned.DownloadsCacheKey = strings.TrimSpace(downloadsCacheKey)
		}
	case "fixed", "fixed_snapshot":
		cloned.DownloadsMode = os_workspace.DownloadsMode_DOWNLOADS_MODE_FIXED_SNAPSHOT
	}

	// Append extra override fragments and recompute BaseRevisionDigest.
	cloned.OverrideFragments = append(cloned.OverrideFragments, extraFrags...)
	if cloned.GetDraftRevision() == 0 {
		cloned.DraftRevision = 1
	}
	cloned.BaseRevisionDigest = cloned.CanonicalDigest()
	return cloned
}

// osConfigEditOptions holds parsed flags for spacewave os config set/diff.
type osConfigEditOptions struct {
	setExprs           cli.StringSlice
	unsetSyms          cli.StringSlice
	domainStr          string
	board              string
	downloadsMode      string
	downloadsCacheKey  string
	downloadsSourceKey string
	save               bool
}

// buildOSConfigEditFlags constructs CLI flags shared by config diff and set.
func buildOSConfigEditFlags(opts *osConfigEditOptions, includeSave bool) []cli.Flag {
	// Define repeatable Kconfig edit and workspace setup flags.
	flags := []cli.Flag{
		&cli.StringSliceFlag{
			Name:        "set",
			Usage:       "set a Kconfig symbol (SYM=VAL, repeatable, e.g. BR2_PACKAGE_JQ=y)",
			Destination: &opts.setExprs,
		},
		&cli.StringSliceFlag{
			Name:        "unset",
			Usage:       "reset a Kconfig symbol override back to baseline (repeatable)",
			Destination: &opts.unsetSyms,
		},
		&cli.StringFlag{
			Name:        "domain",
			Usage:       "override Kconfig domain (buildroot or linux; auto-detected by prefix when omitted)",
			Destination: &opts.domainStr,
		},
		&cli.StringFlag{
			Name:        "board",
			Usage:       "change the SkiffOS hardware board layer (e.g. intel/x64)",
			Destination: &opts.board,
		},
		&cli.StringFlag{
			Name:        "downloads-mode",
			Usage:       "set downloads mode (shared or fixed)",
			Destination: &opts.downloadsMode,
		},
		&cli.StringFlag{
			Name:        "downloads-cache-key",
			Usage:       "explicit Space UnixFS downloads cache key for shared mode",
			Destination: &opts.downloadsCacheKey,
		},
		&cli.StringFlag{
			Name:        "downloads-source-key",
			Usage:       "fixed offline downloads UnixFS object key for fixed mode",
			Destination: &opts.downloadsSourceKey,
		},
	}
	if includeSave {
		flags = append(flags, &cli.BoolFlag{
			Name:        "save",
			Usage:       "commit the verified draft to the Space World (omit to preview diff only)",
			Destination: &opts.save,
		})
	}
	return flags
}

// runOSConfigShow loads and prints the saved SkiffOSWorkspace from the Space World.
func runOSConfigShow(c *cli.Context, common *osCommonArgs) error {
	// Validate output format and mount the Space World.
	outFmt, err := validateOSOutputFormat(common.output)
	if err != nil {
		return err
	}
	host, err := connectOSHost(c, common)
	if err != nil {
		return err
	}
	defer host.release()

	// Resolve and read the saved SkiffOSWorkspace object.
	wsKey, wsObj, err := resolveAndReadWorkspace(c.Context, host.mount.Engine, common.workspaceKey)
	if err != nil {
		return err
	}
	if outFmt == "json" || outFmt == "yaml" {
		return writeStructuredOSValue(os.Stdout, outFmt, wsObj)
	}
	return renderOSWorkspaceConfigText(os.Stdout, wsKey, wsObj)
}

// runOSConfigSearch streams a Kconfig DomainCatalog from the remote OS Host and filters symbols.
func runOSConfigSearch(c *cli.Context, common *osCommonArgs, domainStr, query string, limit int) error {
	// Validate domain, output format, and connect to the remote OS Host.
	domain, err := parseKconfigDomainFlag(domainStr)
	if err != nil {
		return err
	}
	outFmt, err := validateOSOutputFormat(common.output)
	if err != nil {
		return err
	}
	if limit <= 0 {
		limit = 40
	}
	host, err := connectOSHost(c, common)
	if err != nil {
		return err
	}
	defer host.release()

	// Resolve the workspace key and stream the pinned DomainCatalog.
	wsKey, _, err := resolveAndReadWorkspace(c.Context, host.mount.Engine, common.workspaceKey)
	if err != nil {
		return err
	}
	cat, err := streamOSDomainCatalog(c.Context, host, wsKey, domain)
	if err != nil {
		return err
	}

	// Filter symbols case-insensitively by symbol name or prompt.
	matches := filterCatalogSymbols(cat.GetSymbols(), query, limit)
	if outFmt == "json" || outFmt == "yaml" {
		return writeStructuredOSValue(os.Stdout, outFmt, map[string]any{
			"workspaceKey": wsKey,
			"domain":       domain.String(),
			"query":        query,
			"totalSymbols": len(cat.GetSymbols()),
			"matchCount":   len(matches),
			"matches":      matches,
		})
	}
	return renderOSCatalogSearchText(os.Stdout, wsKey, domain, query, len(cat.GetSymbols()), matches)
}

// runOSConfigEdit resolves proposed workspace/Kconfig edits and optionally commits via SaveDraft.
func runOSConfigEdit(c *cli.Context, common *osCommonArgs, opts osConfigEditOptions) error {
	// Parse and validate edits before contacting the remote OS Host.
	outFmt, err := validateOSOutputFormat(common.output)
	if err != nil {
		return err
	}
	edits, domains, err := parseOSConfigEdits(opts.setExprs.Value(), opts.unsetSyms.Value(), opts.domainStr)
	if err != nil {
		return err
	}
	hasWorkspaceFieldEdit := strings.TrimSpace(opts.board) != "" ||
		strings.TrimSpace(opts.downloadsMode) != "" ||
		strings.TrimSpace(opts.downloadsCacheKey) != "" ||
		strings.TrimSpace(opts.downloadsSourceKey) != ""
	if len(edits) == 0 && !hasWorkspaceFieldEdit {
		return errors.New("specify at least one --set SYM=VAL, --unset SYM, --board, or --downloads-mode edit")
	}

	// Connect to the remote OS Host and load the current saved workspace.
	host, err := connectOSHost(c, common)
	if err != nil {
		return err
	}
	defer host.release()
	wsKey, wsObj, err := resolveAndReadWorkspace(c.Context, host.mount.Engine, common.workspaceKey)
	if err != nil {
		return err
	}

	// Apply requested workspace-level field updates on a clone.
	proposed := wsObj.CloneVT()
	wsChanges, err := applyWorkspaceFieldEdits(proposed, opts)
	if err != nil {
		return err
	}
	if len(domains) == 0 && len(edits) == 0 {
		domains = []os_kconfig.KconfigDomain{os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT}
	}

	// Resolve the draft remotely on the OS Host.
	baseRev := wsObj.GetDraftRevision()
	draftRev := baseRev + 1
	resolveResp, err := host.resolveDraft(c.Context, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         draftRev,
		BaseCommittedRevision: baseRev,
		Workspace:             proposed,
		Edits:                 edits,
		Domains:               domains,
	})
	if err != nil {
		return errors.Wrap(err, "resolve draft on remote OS Host")
	}
	resolved, err := extractSolvedDraft(resolveResp.GetSolveState())
	if err != nil {
		return err
	}

	// Commit via SaveDraft only when --save is set and the solver confirmed CanSave.
	var savedRev uint64
	if opts.save {
		if !resolved.GetCanSave() {
			return errors.New("draft resolved with blocking errors and cannot be saved; inspect diagnostics")
		}
		saveResp, serr := host.saveDraft(c.Context, &os_workspace.SaveDraftRequest{
			WorkspaceKey:              wsKey,
			DraftRevision:             draftRev,
			ExpectedCommittedRevision: baseRev,
		})
		if serr != nil {
			return errors.Wrap(serr, "save draft to Space World")
		}
		if !saveResp.GetSaved() {
			return errors.New("save rejected due to concurrent workspace revision conflict; re-run diff and retry")
		}
		savedRev = saveResp.GetState().GetWorkspace().GetDraftRevision()
	}

	// Render structured or tabular diff output.
	if outFmt == "json" || outFmt == "yaml" {
		return writeStructuredOSValue(os.Stdout, outFmt, map[string]any{
			"workspaceKey":     wsKey,
			"baseRevision":     baseRev,
			"draftRevision":    draftRev,
			"saved":            opts.save,
			"savedRevision":    savedRev,
			"canSave":          resolved.GetCanSave(),
			"workspaceChanges": wsChanges,
			"resolved":         resolved,
		})
	}
	return renderOSConfigDiffText(os.Stdout, wsKey, baseRev, savedRev, opts.save, wsChanges, resolved)
}

// runOSConfigRevert discards draft edits and verifies the committed workspace revision.
func runOSConfigRevert(c *cli.Context, common *osCommonArgs) error {
	// Connect to the remote OS Host and read the committed workspace revision.
	outFmt, err := validateOSOutputFormat(common.output)
	if err != nil {
		return err
	}
	host, err := connectOSHost(c, common)
	if err != nil {
		return err
	}
	defer host.release()
	wsKey, wsObj, err := resolveAndReadWorkspace(c.Context, host.mount.Engine, common.workspaceKey)
	if err != nil {
		return err
	}

	// Resolve an empty edit list against the committed revision to clear any remote draft.
	baseRev := wsObj.GetDraftRevision()
	resolveResp, err := host.resolveDraft(c.Context, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         baseRev,
		BaseCommittedRevision: baseRev,
		Workspace:             wsObj.CloneVT(),
		Domains:               []os_kconfig.KconfigDomain{os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT},
	})
	if err != nil {
		return errors.Wrap(err, "revert draft on remote OS Host")
	}
	if _, err := extractSolvedDraft(resolveResp.GetSolveState()); err != nil {
		return err
	}
	if outFmt == "json" || outFmt == "yaml" {
		return writeStructuredOSValue(os.Stdout, outFmt, map[string]any{
			"workspaceKey":      wsKey,
			"committedRevision": baseRev,
			"reverted":          true,
		})
	}
	_, err = fmt.Fprintf(os.Stdout, "Reverted draft for %s to committed revision %d.\n", wsKey, baseRev)
	return err
}

// resolveAndReadWorkspace resolves workspaceKey (or auto-detects the only workspace)
// and returns its key and SkiffOSWorkspace proto from the mounted Space World.
func resolveAndReadWorkspace(
	ctx context.Context,
	engine *sdk_engine.SDKEngine,
	workspaceKey string,
) (string, *os_workspace.SkiffOSWorkspace, error) {
	// Resolve explicit or sole os/workspace key in the Space World.
	key := strings.TrimSpace(workspaceKey)
	if key == "" {
		resolved, err := resolveOnlyWorkspaceKey(ctx, engine)
		if err != nil {
			return "", nil, err
		}
		key = resolved
	}

	// Read the SkiffOSWorkspace body in a short read-only transaction.
	var wsObj *os_workspace.SkiffOSWorkspace
	err := world.ExecTransaction(ctx, engine, false, func(txCtx context.Context, ws world.WorldState) error {
		var lerr error
		wsObj, lerr = world.LookupObjectBody[os_workspace.SkiffOSWorkspace](txCtx, ws, key)
		return lerr
	})
	if err != nil {
		return "", nil, errors.Wrapf(err, "read workspace %q", key)
	}
	return key, wsObj, nil
}

// resolveOnlyWorkspaceKey finds the sole os/workspace object key in engine.
func resolveOnlyWorkspaceKey(ctx context.Context, engine *sdk_engine.SDKEngine) (string, error) {
	// List all os/workspace objects and require an unambiguous single match.
	var matches []string
	err := world.ExecTransaction(ctx, engine, false, func(txCtx context.Context, ws world.WorldState) error {
		var lerr error
		matches, lerr = world_types.ListObjectsWithType(txCtx, ws, os_workspace.SkiffOSWorkspaceTypeID)
		return lerr
	})
	if err != nil {
		return "", err
	}
	if len(matches) == 0 {
		return "", errors.New("no os/workspace objects found in Space; specify --workspace")
	}
	if len(matches) > 1 {
		return "", errors.Errorf("multiple os/workspace objects found (%s); specify --workspace", strings.Join(matches, ", "))
	}
	return matches[0], nil
}

// streamOSDomainCatalog receives all StreamCatalog chunks and unmarshals the DomainCatalog.
func streamOSDomainCatalog(
	ctx context.Context,
	host *osHostConnection,
	workspaceKey string,
	domain os_kconfig.KconfigDomain,
) (*os_kconfig.DomainCatalog, error) {
	// Open the streaming catalog RPC and reassemble ordered protobuf chunks.
	stream, err := host.streamCatalog(ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: workspaceKey,
		Domain:       domain,
	})
	if err != nil {
		return nil, errors.Wrap(err, "stream Kconfig catalog from remote OS Host")
	}
	defer func() { _ = stream.Close() }()
	var buf []byte
	for {
		chunk, rerr := stream.Recv()
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return nil, errors.Wrap(rerr, "receive Kconfig catalog chunk")
		}
		buf = append(buf, chunk.GetData()...)
	}
	cat := &os_kconfig.DomainCatalog{}
	if err := cat.UnmarshalVT(buf); err != nil {
		return nil, errors.Wrap(err, "unmarshal streamed DomainCatalog")
	}
	return cat, nil
}

// parseKconfigDomainFlag parses a CLI domain string into a KconfigDomain enum.
func parseKconfigDomainFlag(raw string) (os_kconfig.KconfigDomain, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "buildroot", "br2":
		return os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, nil
	case "linux", "kernel":
		return os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, nil
	default:
		return os_kconfig.KconfigDomain_KCONFIG_DOMAIN_UNKNOWN, errors.Errorf("unsupported --domain %q (expected buildroot or linux)", raw)
	}
}

// parseOSConfigEdits parses repeatable --set SYM=VAL and --unset SYM expressions
// into typed KconfigEdit messages and the set of affected domains.
func parseOSConfigEdits(
	setExprs []string,
	unsetSyms []string,
	domainOverride string,
) ([]*os_kconfig.KconfigEdit, []os_kconfig.KconfigDomain, error) {
	// Resolve optional explicit domain override.
	var forcedDomain os_kconfig.KconfigDomain
	if strings.TrimSpace(domainOverride) != "" {
		var err error
		forcedDomain, err = parseKconfigDomainFlag(domainOverride)
		if err != nil {
			return nil, nil, err
		}
	}

	// Parse each --set SYM=VAL expression.
	domainSet := make(map[os_kconfig.KconfigDomain]struct{})
	edits := make([]*os_kconfig.KconfigEdit, 0, len(setExprs)+len(unsetSyms))
	for _, raw := range setExprs {
		sym, val, ok := strings.Cut(strings.TrimSpace(raw), "=")
		sym = strings.TrimSpace(sym)
		val = strings.TrimSpace(val)
		if !ok || sym == "" || val == "" {
			return nil, nil, errors.Errorf("invalid --set expression %q (expected SYMBOL=VALUE, e.g. BR2_PACKAGE_JQ=y)", raw)
		}
		dom := inferKconfigDomain(sym, forcedDomain)
		domainSet[dom] = struct{}{}
		edits = append(edits, &os_kconfig.KconfigEdit{
			Domain:     dom,
			SymbolName: sym,
			Value:      val,
		})
	}

	// Parse each --unset SYM expression.
	for _, raw := range unsetSyms {
		sym := strings.TrimSpace(raw)
		if sym == "" {
			return nil, nil, errors.New("empty --unset symbol name")
		}
		dom := inferKconfigDomain(sym, forcedDomain)
		domainSet[dom] = struct{}{}
		edits = append(edits, &os_kconfig.KconfigEdit{
			Domain:     dom,
			SymbolName: sym,
			Reset_:     true,
		})
	}

	// Return deterministic sorted domain list.
	domains := make([]os_kconfig.KconfigDomain, 0, len(domainSet))
	for d := range domainSet {
		domains = append(domains, d)
	}
	slices.Sort(domains)
	return edits, domains, nil
}

// inferKconfigDomain determines Buildroot vs Linux Kconfig domain from symbol prefix.
func inferKconfigDomain(sym string, forced os_kconfig.KconfigDomain) os_kconfig.KconfigDomain {
	if forced != os_kconfig.KconfigDomain_KCONFIG_DOMAIN_UNKNOWN {
		return forced
	}
	if strings.HasPrefix(sym, "CONFIG_") {
		return os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX
	}
	return os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT
}

// applyWorkspaceFieldEdits mutates proposed with requested workspace setup flags
// and returns human-readable before->after change lines.
func applyWorkspaceFieldEdits(proposed *os_workspace.SkiffOSWorkspace, opts osConfigEditOptions) ([]string, error) {
	// Apply board and downloads mode/key changes when specified.
	var changes []string
	if b := strings.TrimSpace(opts.board); b != "" && b != proposed.GetBoard() {
		changes = append(changes, fmt.Sprintf("board: %s -> %s", proposed.GetBoard(), b))
		proposed.Board = b
	}
	if dm := strings.ToLower(strings.TrimSpace(opts.downloadsMode)); dm != "" {
		switch dm {
		case "shared", "shared_cache":
			if proposed.GetDownloadsMode() != os_workspace.DownloadsMode_DOWNLOADS_MODE_SHARED_CACHE {
				changes = append(changes, fmt.Sprintf("downloads_mode: %s -> DOWNLOADS_MODE_SHARED_CACHE", proposed.GetDownloadsMode().String()))
				proposed.DownloadsMode = os_workspace.DownloadsMode_DOWNLOADS_MODE_SHARED_CACHE
			}
		case "fixed", "fixed_snapshot":
			if proposed.GetDownloadsMode() != os_workspace.DownloadsMode_DOWNLOADS_MODE_FIXED_SNAPSHOT {
				changes = append(changes, fmt.Sprintf("downloads_mode: %s -> DOWNLOADS_MODE_FIXED_SNAPSHOT", proposed.GetDownloadsMode().String()))
				proposed.DownloadsMode = os_workspace.DownloadsMode_DOWNLOADS_MODE_FIXED_SNAPSHOT
			}
		default:
			return nil, errors.Errorf("invalid --downloads-mode %q (expected shared or fixed)", opts.downloadsMode)
		}
	}
	if ck := strings.TrimSpace(opts.downloadsCacheKey); ck != "" {
		changes = append(changes, fmt.Sprintf("downloads_cache_key: %s -> %s", proposed.GetDownloadsCacheKey(), ck))
		proposed.DownloadsCacheKey = ck
	}
	if sk := strings.TrimSpace(opts.downloadsSourceKey); sk != "" {
		changes = append(changes, fmt.Sprintf("downloads_source_key: %s -> %s", proposed.GetDownloadsSourceKey(), sk))
		proposed.DownloadsSourceKey = sk
	}
	return changes, nil
}

// extractSolvedDraft validates a SolveState and returns its SolveResolved body
// or an actionable error describing conflicts, staleness, or solver failures.
func extractSolvedDraft(st *os_workspace.SolveState) (*os_workspace.SolveResolved, error) {
	if st == nil {
		return nil, errors.New("remote OS Host returned empty solve state")
	}
	switch s := st.GetState().(type) {
	case *os_workspace.SolveState_Resolved:
		return s.Resolved, nil
	case *os_workspace.SolveState_Conflict:
		var msgs []string
		for _, c := range s.Conflict.GetConflicts() {
			msgs = append(msgs, fmt.Sprintf("%s (local=%q)", c.GetTarget(), c.GetLocalValue()))
		}
		for _, d := range s.Conflict.GetDiagnostics() {
			msgs = append(msgs, fmt.Sprintf("%s: %s", d.GetSymbolName(), d.GetMessage()))
		}
		return nil, errors.Errorf("draft conflict (head rev %d): %s", s.Conflict.GetActualHeadRevision(), strings.Join(msgs, "; "))
	case *os_workspace.SolveState_Failed:
		return nil, errors.Errorf("remote Kconfig solve failed: %s", s.Failed.GetMessage())
	case *os_workspace.SolveState_Stale:
		return nil, errors.Errorf("remote Kconfig solve is stale: %s", s.Stale.GetReason())
	default:
		return nil, errors.New("remote Kconfig solve did not reach a resolved state")
	}
}

// filterCatalogSymbols returns up to limit symbols whose name or prompt matches query.
func filterCatalogSymbols(symbols []*os_kconfig.SymbolEntry, query string, limit int) []*os_kconfig.SymbolEntry {
	q := strings.ToLower(strings.TrimSpace(query))
	out := make([]*os_kconfig.SymbolEntry, 0, min(limit, len(symbols)))
	for _, sym := range symbols {
		if q != "" {
			nameMatch := strings.Contains(strings.ToLower(sym.GetName()), q)
			promptMatch := strings.Contains(strings.ToLower(sym.GetPrompt()), q)
			if !nameMatch && !promptMatch {
				continue
			}
		}
		out = append(out, sym)
		if len(out) >= limit {
			break
		}
	}
	return out
}

// renderOSWorkspaceConfigText writes a human-readable summary of a SkiffOSWorkspace.
func renderOSWorkspaceConfigText(w io.Writer, wsKey string, ws *os_workspace.SkiffOSWorkspace) error {
	// Print top-level workspace identity and source mode fields.
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintf(tw, "Workspace:\t%s\n", wsKey)
	_, _ = fmt.Fprintf(tw, "Name:\t%s\n", ws.GetName())
	_, _ = fmt.Fprintf(tw, "Revision:\t%d\n", ws.GetDraftRevision())
	_, _ = fmt.Fprintf(tw, "Board:\t%s\n", ws.GetBoard())
	_, _ = fmt.Fprintf(tw, "Source Mode:\t%s\n", formatSystemSourceMode(ws.GetSourceMode()))
	_, _ = fmt.Fprintf(tw, "Downloads Mode:\t%s\n", formatDownloadsMode(ws.GetDownloadsMode(), ws))

	// Print optional downloads, kernel, and config digest pins.
	if ck := ws.GetDownloadsCacheKey(); ck != "" {
		_, _ = fmt.Fprintf(tw, "Downloads Cache:\t%s\n", ck)
	}
	if sk := ws.GetDownloadsSourceKey(); sk != "" {
		_, _ = fmt.Fprintf(tw, "Downloads Pin:\t%s@%s\n", sk, ws.GetDownloadsRevision())
	}
	if lr := ws.GetLinuxRevision(); lr != "" {
		_, _ = fmt.Fprintf(tw, "Linux Revision:\t%s\n", lr)
	}
	_, _ = fmt.Fprintf(tw, "Buildroot Digest:\t%s\n", ws.GetBuildrootConfigDigest())
	_, _ = fmt.Fprintf(tw, "Linux Digest:\t%s\n", ws.GetLinuxConfigDigest())
	if err := tw.Flush(); err != nil {
		return err
	}

	// Print ordered layers and saved override fragments.
	if len(ws.GetLayers()) > 0 {
		_, _ = fmt.Fprintln(w, "\nLayers:")
		for i, l := range ws.GetLayers() {
			_, _ = fmt.Fprintf(w, "  %d. %s\n", i+1, l.GetName())
		}
	}
	if len(ws.GetOverrideFragments()) > 0 {
		_, _ = fmt.Fprintln(w, "\nOverride Fragments:")
		for _, frag := range ws.GetOverrideFragments() {
			_, _ = fmt.Fprintf(w, "  - %s (%d bytes)\n", frag.GetPath(), len(frag.GetContent()))
		}
	}
	return nil
}

// renderOSCatalogSearchText writes matching Kconfig symbols as an aligned table.
func renderOSCatalogSearchText(
	w io.Writer,
	wsKey string,
	domain os_kconfig.KconfigDomain,
	query string,
	total int,
	matches []*os_kconfig.SymbolEntry,
) error {
	// Write header and aligned symbol table.
	_, _ = fmt.Fprintf(w, "Catalog %s (%s): %d matches of %d symbols (query=%q)\n\n", wsKey, formatKconfigDomain(domain), len(matches), total, query)
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "SYMBOL\tVALUE\tBASELINE\tPROMPT")
	for _, s := range matches {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", s.GetName(), s.GetEffectiveValue(), s.GetBaselineValue(), s.GetPrompt())
	}
	return tw.Flush()
}

// renderOSConfigDiffText prints workspace field changes and resolved Kconfig symbol diffs.
func renderOSConfigDiffText(
	w io.Writer,
	wsKey string,
	baseRev uint64,
	savedRev uint64,
	saved bool,
	wsChanges []string,
	resolved *os_workspace.SolveResolved,
) error {
	// Print header showing preview vs saved status.
	status := "PREVIEW (not saved; pass --save to commit)"
	if saved {
		status = fmt.Sprintf("SAVED (rev %d -> %d)", baseRev, savedRev)
	}
	_, _ = fmt.Fprintf(w, "Workspace: %s\nStatus:    %s\nCan save:  %v\n", wsKey, status, resolved.GetCanSave())
	if len(wsChanges) > 0 {
		_, _ = fmt.Fprintln(w, "\nWorkspace Changes:")
		for _, ch := range wsChanges {
			_, _ = fmt.Fprintf(w, "  %s\n", ch)
		}
	}

	// Print changed symbols for each evaluated domain, omitting unchanged override entries.
	for _, dr := range []*os_kconfig.DomainResolution{resolved.GetBuildroot(), resolved.GetLinux()} {
		if dr == nil {
			continue
		}
		_, _ = fmt.Fprintf(w, "\n%s (roundtrip_verified=%v, digest=%s):\n",
			formatKconfigDomain(dr.GetDomain()), dr.GetRoundtripVerified(), dr.GetEffectiveConfigDigest())
		var visible []*os_kconfig.SymbolEntry
		unchanged := 0
		for _, sym := range dr.GetChangedSymbols() {
			if isEffectiveKconfigDiff(sym) {
				visible = append(visible, sym)
			} else {
				unchanged++
			}
		}
		if len(visible) == 0 {
			_, _ = fmt.Fprintln(w, "  (no symbol value changes)")
		} else {
			tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
			_, _ = fmt.Fprintln(tw, "  SYMBOL\tBASELINE\tEFFECTIVE\tREQUESTED")
			for _, sym := range visible {
				_, _ = fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n",
					sym.GetName(), sym.GetBaselineValue(), sym.GetEffectiveValue(), sym.GetRequestedValue())
			}
			if err := tw.Flush(); err != nil {
				return err
			}
		}
		if unchanged > 0 {
			_, _ = fmt.Fprintf(w, "  (%d unchanged override entries omitted)\n", unchanged)
		}
	}
	return nil
}

// isEffectiveKconfigDiff reports whether sym changed from baseline, diverged
// from its requested value, or is blocked by a solver constraint.
func isEffectiveKconfigDiff(sym *os_kconfig.SymbolEntry) bool {
	if sym.GetBlocked() {
		return true
	}
	if sym.GetEffectiveValue() != sym.GetBaselineValue() {
		return true
	}
	req := sym.GetRequestedValue()
	return req != "" && req != sym.GetEffectiveValue()
}

// formatSystemSourceMode returns a concise label for a SystemSourceMode enum.
func formatSystemSourceMode(mode os_workspace.SystemSourceMode) string {
	switch mode {
	case os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SKIFFOS:
		return "SkiffOS"
	case os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_STANDALONE_BUILDROOT:
		return "Standalone Buildroot"
	case os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SPACEWAVE_OS:
		return "Spacewave OS"
	default:
		return "SkiffOS (default)"
	}
}

// formatDownloadsMode returns a human label matching the web and TUI editors.
func formatDownloadsMode(mode os_workspace.DownloadsMode, ws *os_workspace.SkiffOSWorkspace) string {
	switch mode {
	case os_workspace.DownloadsMode_DOWNLOADS_MODE_SHARED_CACHE:
		return "Shared Space cache (default)"
	case os_workspace.DownloadsMode_DOWNLOADS_MODE_FIXED_SNAPSHOT:
		return "Fixed offline snapshot"
	default:
		if ws.GetDownloadsSourceKey() != "" {
			return "Fixed offline snapshot"
		}
		return "Shared Space cache (default)"
	}
}

// formatKconfigDomain returns a human label for a KconfigDomain enum.
func formatKconfigDomain(domain os_kconfig.KconfigDomain) string {
	switch domain {
	case os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT:
		return "Buildroot"
	case os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX:
		return "Linux"
	default:
		return "Unknown"
	}
}

// writeStructuredOSValue formats v as indented JSON or YAML without encoding/json.
func writeStructuredOSValue(w io.Writer, format string, v any) error {
	// Marshal proto messages directly via protobuf-go-lite, and structured maps via sigs.k8s.io/yaml.
	var jsonBytes []byte
	var err error
	if pb, ok := v.(interface{ MarshalJSON() ([]byte, error) }); ok {
		jsonBytes, err = marshalOSProtoJSON(pb)
	} else {
		var y []byte
		y, err = yaml.Marshal(v)
		if err == nil {
			if format == "yaml" {
				_, err = w.Write(y)
				return err
			}
			jsonBytes, err = yaml.YAMLToJSON(y)
		}
	}
	if err != nil {
		return err
	}
	return formatOutput(jsonBytes, format)
}
