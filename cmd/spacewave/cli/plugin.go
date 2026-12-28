//go:build !js

package spacewave_cli

import (
	"context"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	protojson "github.com/aperturerobotics/protobuf-go-lite/json"
	timestamppb "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	cli_entrypoint "github.com/s4wave/spacewave/bldr/cli/entrypoint"
	devtool_store "github.com/s4wave/spacewave/bldr/devtool/store"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_world "github.com/s4wave/spacewave/bldr/manifest/world"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	space_world_ops "github.com/s4wave/spacewave/core/space/world/ops"
	"github.com/s4wave/spacewave/db/block"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_gzip "github.com/s4wave/spacewave/db/block/transform/gzip"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

const defaultPluginHostObjectKey = "plugin-host"

// newPluginCommand builds the plugin command group.
func newPluginCommand(getBus func() cli_entrypoint.CliBus, frees *CollectorFrees) *cli.Command {
	return &cli.Command{
		Name:    "plugin",
		Aliases: []string{"plugins"},
		Usage:   "manage space plugins",
		Subcommands: []*cli.Command{
			buildPluginListCommand(),
			buildPluginSetCommand(true),
			buildPluginSetCommand(false),
			newPluginRestartCommand(),
			newPluginRollbackCommand(),
			newPluginPruneCommand(),
			buildPluginBackgroundCommand(),
			buildPluginImportManifestCommand(getBus, frees),
			newPluginApprovalsCommand(),
		},
	}
}

// buildPluginImportManifestCommand builds the plugin import-manifest subcommand.
func buildPluginImportManifestCommand(getBus func() cli_entrypoint.CliBus, frees *CollectorFrees) *cli.Command {
	// Declare the import flags and return the command.
	var dbPath string
	var manifestID string
	var objectKey string
	var targetDBPath string
	return &cli.Command{
		Name:  "import-manifest",
		Usage: "import a built manifest into the local plugin host store, replacing earlier imports of it",
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:        "db",
				Usage:       "path to .bldr/ directory containing the devtool DB",
				Required:    true,
				Destination: &dbPath,
			},
			&cli.StringFlag{
				Name:        "manifest-id",
				Usage:       "manifest identifier",
				Required:    true,
				Destination: &manifestID,
			},
			&cli.StringFlag{
				Name:        "object-key",
				Usage:       "plugin host object key to import into",
				Value:       defaultPluginHostObjectKey,
				Destination: &objectKey,
			},
			&cli.StringFlag{
				Name:        "target-db",
				Usage:       "optional path to target .bldr/ devtool DB; defaults to the running daemon world",
				Destination: &targetDBPath,
			},
		},
		Action: func(c *cli.Context) error {
			// The lazy bus can open account volumes during an offline import.
			// Keep their existing counts valid until serve resumes collection.
			frees.SetPreserveOnImport()
			return runPluginImportManifest(c.Context, getBus, dbPath, targetDBPath, manifestID, objectKey)
		},
	}
}

func runPluginImportManifest(
	ctx context.Context,
	getBus func() cli_entrypoint.CliBus,
	dbPath string,
	targetDBPath string,
	manifestID string,
	objectKey string,
) error {
	// Require a CLI bus and an object key.
	cliBus := getBus()
	if cliBus == nil {
		return errors.New("bus not initialized")
	}
	if objectKey == "" {
		return errors.New("object-key is required")
	}

	// Open a copy of the source devtool volume, which this function only
	// reads, and look up the manifests.
	le := cliBus.GetLogger()
	src, err := devtool_store.OpenVolumeCopy(ctx, le, dbPath)
	if err != nil {
		return errors.Wrap(err, "open devtool storage")
	}
	defer src.Close()
	collectedManifests, err := devtool_store.LookupManifests(ctx, le, src, manifestID)
	if err != nil {
		return errors.Wrap(err, "lookup manifest")
	}

	// Build the gzip block transformer.
	sfs := block_transform.NewStepFactorySet()
	sfs.AddStepFactory(transform_gzip.NewStepFactory())
	transformConf, err := block_transform.NewConfig([]config.Config{&transform_gzip.Config{}})
	if err != nil {
		return errors.Wrap(err, "build transform config")
	}
	xfrm, err := block_transform.NewTransformer(
		controller.ConstructOpts{Logger: le},
		sfs,
		transformConf,
	)
	if err != nil {
		return errors.Wrap(err, "build block transformer")
	}

	// Open the destination volume and World engine.
	var destEngine world.Engine
	var destClose func() error
	destBucketID := cliBus.GetWorldEngineID()
	if targetDBPath == "" {
		destEngine = cliBus.GetWorldEngine()
	} else {
		dest, err := devtool_store.OpenVolume(ctx, le, targetDBPath)
		if err != nil {
			return errors.Wrap(err, "open target devtool storage")
		}
		defer dest.Close()
		targetEng, err := devtool_store.OpenWorld(ctx, le, dest, false)
		if err != nil {
			return errors.Wrap(err, "open target devtool world")
		}
		destEngine = targetEng
		destClose = targetEng.Close
		destBucketID = devtool_store.BucketID
	}
	if destClose != nil {
		defer destClose()
	}

	// Copy each manifest block DAG into the destination under a stage, which
	// holds the copies until the transaction below links them.
	stage, err := destEngine.StageWorldState(ctx)
	if err != nil {
		return errors.Wrap(err, "stage world state")
	}
	defer stage.Release()
	cursor, err := stage.BuildStorageCursor(ctx)
	if err != nil {
		return errors.Wrap(err, "build storage cursor")
	}
	defer cursor.Release()
	for _, collected := range collectedManifests {
		rootRef := collected.ManifestRef.GetRootRef()
		if err := copyManifestBlockDAG(ctx, rootRef, src, cursor.GetBlockStore(), xfrm); err != nil {
			return errors.Wrap(err, "copy manifest blocks")
		}
	}

	// Open a transaction and create the manifest store.
	tx, err := destEngine.NewTransaction(ctx, true)
	if err != nil {
		return errors.Wrap(err, "new transaction")
	}
	defer tx.Discard()
	if _, err := bldr_manifest_world.CreateManifestStore(ctx, tx, objectKey); err != nil {
		return errors.Wrap(err, "create plugin host manifest store")
	}

	// Replace earlier imports of the manifest, such as another build type at
	// the same revision, so the store selects exactly the imported builds.
	imported := make([]string, 0, len(collectedManifests))
	keep := make(map[string]struct{}, len(collectedManifests))
	for _, collected := range collectedManifests {
		key := bldr_manifest.NewManifestKey(objectKey, collected.Manifest.GetMeta())
		imported = append(imported, key)
		keep[key] = struct{}{}
	}
	previous, _, err := bldr_manifest_world.CollectManifestsForManifestID(ctx, tx, manifestID, nil, objectKey)
	if err != nil {
		return errors.Wrap(err, "collect previous manifests")
	}
	for _, prev := range previous {
		if _, ok := keep[prev.ManifestKey]; ok {
			continue
		}
		if _, err := tx.DeleteObject(ctx, prev.ManifestKey); err != nil {
			return errors.Wrap(err, "remove previous manifest")
		}
	}

	// Record each imported manifest.
	for i, collected := range collectedManifests {
		manifestKey := imported[i]
		objRef := collected.ManifestRef.Clone()
		objRef.BucketId = destBucketID
		objRef.TransformConf = transformConf
		if _, _, err := bldr_manifest_world.SetManifest(ctx, tx, "", manifestKey, objRef); err != nil {
			return errors.Wrap(err, "set manifest")
		}
		if err := tx.SetGraphQuad(ctx, bldr_manifest_world.NewManifestQuad(objectKey, manifestKey, manifestID)); err != nil {
			return errors.Wrap(err, "link manifest")
		}
	}

	// Commit and sync the import, then print each manifest key.
	if err := tx.Commit(ctx); err != nil {
		return errors.Wrap(err, "commit manifest import")
	}
	if _, err := destEngine.Sync(ctx); err != nil {
		return errors.Wrap(err, "sync manifest import")
	}
	for _, manifestKey := range imported {
		os.Stdout.WriteString("imported: " + manifestKey + "\n")
	}
	return nil
}

func copyManifestBlockDAG(
	ctx context.Context,
	rootRef *block.BlockRef,
	src block.StoreOps,
	dest block.StoreOps,
	xfrm block.Transformer,
) error {
	if rootRef.GetEmpty() {
		return nil
	}
	visited := make(map[string]bool)
	return copyManifestBlock(ctx, rootRef, bldr_manifest.NewManifestBlock, src, dest, xfrm, visited)
}

func copyManifestBlock(
	ctx context.Context,
	ref *block.BlockRef,
	ctor block.Ctor,
	src block.StoreOps,
	dest block.StoreOps,
	xfrm block.Transformer,
	visited map[string]bool,
) error {
	// Skip an empty or already visited ref and check whether the destination has it.
	if ref.GetEmpty() {
		return nil
	}
	refStr := ref.MarshalString()
	if visited[refStr] {
		return nil
	}
	visited[refStr] = true
	exists, err := dest.GetBlockExists(ctx, ref)
	if err != nil {
		return errors.Wrapf(err, "check block exists: %s", refStr)
	}

	// Read the block from the destination when it exists, otherwise from the source.
	store := src
	if exists {
		store = dest
	}
	data, found, err := store.GetBlock(ctx, ref)
	if err != nil {
		return errors.Wrapf(err, "get block: %s", refStr)
	}
	if !found {
		return errors.Wrapf(block.ErrNotFound, "block: %s", refStr)
	}

	// Decode before writing so the write records the block's refs. A ref
	// with a transform id decodes under the conf the id names among those of
	// the block that holds it.
	var blk block.Block
	if ctor != nil {
		xfrm, err = block.ResolveRefTransformer(xfrm, ref)
		if err != nil {
			return errors.Wrapf(err, "resolve transform: %s", refStr)
		}
		decoded := data
		if xfrm != nil {
			decoded, err = xfrm.DecodeBlock(data)
			if err != nil {
				return errors.Wrapf(err, "decode block: %s", refStr)
			}
		}
		blk = ctor()
		if err := blk.UnmarshalVT(decoded); err != nil {
			return errors.Wrapf(err, "unmarshal block: %s", refStr)
		}
	}
	edges, err := block.ExtractEdges(blk)
	if err != nil {
		return errors.Wrapf(err, "get block refs: %s", refStr)
	}

	// Put a block the destination holds too: presence does not establish
	// ownership, and the put is what holds it and its children.
	putOpts := &block.PutOpts{
		ForceBlockRef: block.IdentityRef(ref),
		Refs:          block.IdentityRefs(edges.Walk),
		HeldRefs:      block.IdentityRefs(edges.Held),
		RefsKnown:     blk != nil,
	}
	if _, _, err := dest.PutBlock(ctx, data, putOpts); err != nil {
		return errors.Wrapf(err, "put block: %s", refStr)
	}
	if blk == nil {
		return nil
	}
	return followManifestBlockRefs(ctx, blk, src, dest, xfrm, visited)
}

func followManifestBlockRefs(
	ctx context.Context,
	blk any,
	src block.StoreOps,
	dest block.StoreOps,
	xfrm block.Transformer,
	visited map[string]bool,
) error {
	if withRefs, ok := blk.(block.BlockWithRefs); ok {
		refs, err := withRefs.GetBlockRefs()
		if err != nil {
			return errors.Wrap(err, "get block refs")
		}
		for id, childRef := range refs {
			childCtor := withRefs.GetBlockRefCtor(id)
			if err := copyManifestBlock(ctx, childRef, childCtor, src, dest, xfrm, visited); err != nil {
				return err
			}
		}
	}
	if withSubBlocks, ok := blk.(block.BlockWithSubBlocks); ok {
		for _, sub := range withSubBlocks.GetSubBlocks() {
			if sub == nil || sub.IsNil() {
				continue
			}
			if err := followManifestBlockRefs(ctx, sub, src, dest, xfrm, visited); err != nil {
				return err
			}
		}
	}
	return nil
}

func pluginLifecycleStateLabel(state s4wave_space.SpacePluginLifecycleState) string {
	const prefix = "SpacePluginLifecycleState_"
	return strings.ToLower(strings.TrimPrefix(state.String(), prefix))
}

// formatPluginStatus renders one plugin row, with times in loc.
func formatPluginStatus(p *s4wave_space.SpacePluginStatus, loc *time.Location) string {
	// Lead with the plugin, its state, and whether the selected rev is live.
	fields := []string{p.GetPluginId(), pluginLifecycleStateLabel(p.GetState())}
	if revs := formatPluginRevisions(p, loc); revs != "" {
		fields = append(fields, revs)
	}
	if detail := p.GetDetail(); detail != "" {
		fields = append(fields, detail)
	}
	if description := p.GetDescription(); description != "" {
		fields = append(fields, description)
	}
	return strings.Join(fields, "  ") + "\n"
}

// samePluginManifestContent reports whether two encoded manifest references
// name the same root block and transform configuration, ignoring bucket ID.
// Empty or unparseable references fall back to exact string equality.
func samePluginManifestContent(a, b string) bool {
	// Fall back to string equality when either ref is empty or unparseable.
	if a == "" || b == "" {
		return a == b
	}
	aRef, err := bucket.ParseObjectRef(a)
	if err != nil || aRef == nil || aRef.GetRootRef().GetEmpty() {
		return a == b
	}
	bRef, err := bucket.ParseObjectRef(b)
	if err != nil || bRef == nil || bRef.GetRootRef().GetEmpty() {
		return a == b
	}
	return sameObjectRefContent(aRef, bRef)
}

// sameObjectRefContent reports whether two parsed object refs share the same
// root block hash and transform configuration, ignoring bucket ID.
func sameObjectRefContent(a, b *bucket.ObjectRef) bool {
	// Compare root hash and transform fields while ignoring bucket ID.
	if a == nil || b == nil {
		return a == b
	}
	aRoot, bRoot := a.GetRootRef(), b.GetRootRef()
	if aRoot.GetEmpty() || bRoot.GetEmpty() {
		return a.EqualVT(b)
	}
	if !aRoot.EqualsRef(bRoot) {
		return false
	}
	return aRoot.GetTransformId() == bRoot.GetTransformId() &&
		a.SameTransformTable(b.GetTransformConfId(), b.GetEarlierTransformConfs()) &&
		sameOptionalBlockRef(a.GetTransformConfRef(), b.GetTransformConfRef()) &&
		sameOptionalTransformConf(a.GetTransformConf(), b.GetTransformConf())
}

// sameOptionalBlockRef compares two optional block refs treating nil and empty as equal.
func sameOptionalBlockRef(a, b *block.BlockRef) bool {
	if a.SizeVT() == 0 && b.SizeVT() == 0 {
		return true
	}
	return a.EqualVT(b)
}

// sameOptionalTransformConf compares two optional transform configs treating nil and empty as equal.
func sameOptionalTransformConf(a, b *block_transform.Config) bool {
	if a.SizeVT() == 0 && b.SizeVT() == 0 {
		return true
	}
	return a.EqualVT(b)
}

// formatPluginRevisions says whether the selected manifest is the running one
// and, when not, where the swap between them stands.
func formatPluginRevisions(p *s4wave_space.SpacePluginStatus, loc *time.Location) string {
	// Compare the selected and running manifests by ref.
	selected, running := p.GetManifestRef(), p.GetRunningManifestRef()
	selectedRev := "rev " + strconv.FormatUint(p.GetManifestRev(), 10)
	var revs string
	switch {
	case selected == "" && running == "":
		// Nothing is selected while a pinned build awaits approval.
		return strings.TrimPrefix(formatPluginSwap(p.GetPluginId(), p.GetSwap(), loc), "; ")
	case running == "":
		revs = selectedRev + " selected, none running"
	case samePluginManifestContent(selected, running):
		revs = selectedRev + " live"
	case selected == "":
		revs = "rev " + strconv.FormatUint(p.GetRunningManifestRev(), 10) + " running, none selected"
	case p.GetManifestRev() == p.GetRunningManifestRev():
		revs = selectedRev + " selected, another build of " + selectedRev + " running"
	default:
		revs = selectedRev + " selected, rev " + strconv.FormatUint(p.GetRunningManifestRev(), 10) + " running"
	}
	return revs + formatPluginSwap(p.GetPluginId(), p.GetSwap(), loc)
}

// formatPluginSwap renders a swap state that has a candidate in flight or
// failed, describing what the swap waits for and the next step.
func formatPluginSwap(pluginID string, swap *bldr_plugin.PluginSwap, loc *time.Location) string {
	// Render each state with its times as local clock times.
	clock := func(ts *timestamppb.Timestamp) string { return ts.AsTime().In(loc).Format("15:04:05") }
	if st := swap.GetPreparing(); st != nil {
		return "; preparing rev " + strconv.FormatUint(st.GetCandidateManifestRev(), 10) + " since " + clock(st.GetStartedAt())
	}
	if st := swap.GetWaiting(); st != nil {
		return "; rev " + strconv.FormatUint(st.GetCandidateManifestRev(), 10) +
			" waits since " + clock(st.GetSinceAt()) +
			" for the running worker to answer its activation check; " + swapWaitingNextStep(pluginID)
	}
	if st := swap.GetCheckingApproval(); st != nil {
		return "; checking approval of rev " + strconv.FormatUint(st.GetCandidateManifestRev(), 10) +
			" on this device since " + clock(st.GetSinceAt())
	}
	if st := swap.GetAwaitingApproval(); st != nil {
		return "; rev " + strconv.FormatUint(st.GetCandidateManifestRev(), 10) +
			" awaits approval on this device since " + clock(st.GetSinceAt())
	}
	if st := swap.GetFailed(); st != nil {
		next := "retries on the next deploy or host change"
		if st.GetRetryAt() != nil {
			next = "retry at " + clock(st.GetRetryAt())
		}
		return "; rev " + strconv.FormatUint(st.GetCandidateManifestRev(), 10) +
			" failed at " + clock(st.GetFailedAt()) + ": " + st.GetErrorMessage() + "; " + next
	}
	return ""
}

func marshalPluginListJSON(plugins []*s4wave_space.SpacePluginStatus) ([]byte, error) {
	data, err := protojson.MarshalSlice(protojson.MarshalerConfig{}, plugins)
	if err != nil {
		return nil, errors.Wrap(err, "marshal plugin list")
	}
	return data, nil
}

func writePluginListJSON(plugins []*s4wave_space.SpacePluginStatus, outputFormat string) error {
	data, err := marshalPluginListJSON(plugins)
	if err != nil {
		return err
	}
	return formatOutput(data, outputFormat)
}

// buildPluginListCommand builds the plugin list subcommand.
func buildPluginListCommand() *cli.Command {
	var statePath string
	var sessionIdx uint
	var outputFormat string
	return &cli.Command{
		Name:  "list",
		Usage: "list plugins, their load state, and whether the selected rev is live",
		Flags: append(clientFlags(&statePath, &sessionIdx),
			&cli.StringFlag{
				Name:    "space",
				Usage:   "space ID (auto-detected if only one space)",
				EnvVars: []string{"SPACEWAVE_SPACE"},
			},
			&cli.BoolFlag{
				Name:    "watch",
				Usage:   "watch for changes (append mode)",
				EnvVars: []string{"SPACEWAVE_WATCH"},
			},
			&cli.StringFlag{
				Name:        "output",
				Aliases:     []string{"o"},
				Usage:       "output format (text/json/yaml)",
				EnvVars:     []string{"SPACEWAVE_OUTPUT"},
				Value:       "text",
				Destination: &outputFormat,
			},
		),
		Action: func(c *cli.Context) error {
			// Connect to the daemon for the Space contents watch.
			ctx := c.Context
			spaceID := c.String("space")
			watch := c.Bool("watch")
			return withDaemonSession(ctx, c, statePath, sessionIdx, func(client *sdkClient, sess *s4wave_session.Session) error {
				// Resolve the Space ID.
				var err error
				spaceID, err = client.resolveSpaceID(ctx, sess, spaceID)
				if err != nil {
					return err
				}

				// Mount the Space service.
				spaceSvc, spaceCleanup, err := client.mountSpace(ctx, sess, spaceID)
				if err != nil {
					return err
				}
				defer spaceCleanup()

				// Mount the Space contents service.
				contentsSvc, contentsCleanup, err := client.mountSpaceContents(ctx, spaceSvc)
				if err != nil {
					return err
				}
				defer contentsCleanup()

				// Watch Space contents and print each plugin snapshot.
				strm, err := contentsSvc.WatchState(ctx, &s4wave_space.WatchSpaceContentsStateRequest{})
				if err != nil {
					return errors.Wrap(err, "watch state")
				}
				defer strm.Close()
				w := os.Stdout
				for {
					state, err := strm.Recv()
					if err != nil {
						return errors.Wrap(err, "recv state")
					}

					plugins := state.GetPlugins()
					if outputFormat == "json" || outputFormat == "yaml" {
						if err := writePluginListJSON(plugins, outputFormat); err != nil {
							return err
						}
					} else {
						requested := state.GetRequestedPluginIds()
						if len(plugins) == 0 && len(requested) == 0 {
							w.WriteString("no plugins\n")
						}
						for _, p := range plugins {
							w.WriteString(formatPluginStatus(p, time.Local))
						}
						for _, id := range requested {
							w.WriteString(id + "  requested  not listed; a load is waiting for it\n")
						}
					}

					if !watch {
						return nil
					}
					w.WriteString("--- " + time.Now().Format(time.RFC3339) + " ---\n")
				}
			})
		},
	}
}

// buildPluginSetCommand builds the subcommand that adds a plugin to, or
// removes it from, the Space settings or, with --account, the account plugin
// list every Space of the account loads.
func buildPluginSetCommand(add bool) *cli.Command {
	// Name the subcommand for its direction.
	var statePath string
	var sessionIdx uint
	name, usage, verb := "remove", "remove a plugin from space or account settings", "removed"
	if add {
		name, usage, verb = "add", "add a plugin to space or account settings", "added"
	}
	flags := append(clientFlags(&statePath, &sessionIdx),
		&cli.StringFlag{
			Name:    "space",
			Usage:   "space ID (auto-detected if only one space)",
			EnvVars: []string{"SPACEWAVE_SPACE"},
		},
		&cli.BoolFlag{
			Name:  "account",
			Usage: "change the account plugin list instead of one Space",
		},
	)
	if add {
		flags = append(flags,
			&cli.StringFlag{
				Name:  "manifest-key",
				Usage: "pin a specific immutable manifest key in SpaceSettings.PluginInstallations",
			},
			&cli.BoolFlag{
				Name:  "pin",
				Usage: "pin the Space's latest deployed immutable manifest per platform so future deploys retain a rollback pin",
			},
			&cli.StringFlag{
				Name:  "catalog-space",
				Usage: "follow (or with --manifest-key, pin) this plugin from a Device-approved catalog Space",
			},
		)
	}
	return &cli.Command{
		Name:      name,
		Usage:     usage,
		ArgsUsage: "<manifest-id>",
		Flags:     flags,
		Action: func(c *cli.Context) error {
			// Require a manifest ID.
			manifestID := c.Args().First()
			if manifestID == "" {
				return errors.New("manifest ID required")
			}

			// Connect to the daemon.
			ctx := c.Context
			return withDaemonSession(ctx, c, statePath, sessionIdx, func(client *sdkClient, sess *s4wave_session.Session) error {
				// Change the account plugin list.
				if c.Bool("account") {
					if add && (c.String("manifest-key") != "" || c.Bool("pin") || c.String("catalog-space") != "") {
						return errors.New("--manifest-key, --pin, and --catalog-space apply to a Space, not --account")
					}
					if err := sess.SetAccountPlugin(ctx, manifestID, add); err != nil {
						return errors.Wrap(err, "set account plugin")
					}
					os.Stdout.WriteString("account " + verb + ": " + manifestID + "\n")
					return nil
				}

				// Resolve and mount the Space.
				spaceID, err := client.resolveSpaceID(ctx, sess, c.String("space"))
				if err != nil {
					return err
				}
				spaceSvc, spaceCleanup, err := client.mountSpace(ctx, sess, spaceID)
				if err != nil {
					return err
				}
				defer spaceCleanup()

				// Change the Space settings.
				if add {
					manifestKey := c.String("manifest-key")
					catalogSpaceArg := strings.TrimSpace(c.String("catalog-space"))
					if catalogSpaceArg != "" && c.Bool("pin") {
						return errors.New("--catalog-space and --pin are exclusive")
					}
					if catalogSpaceArg != "" {
						return addCatalogSpacePlugin(ctx, client, sess, spaceSvc, manifestID, catalogSpaceArg, manifestKey, verb)
					}
					if manifestKey != "" && c.Bool("pin") {
						return errors.New("--manifest-key and --pin are exclusive")
					}
					if c.Bool("pin") {
						engine, engineCleanup, err := client.accessWorldEngine(ctx, spaceSvc)
						if err != nil {
							return err
						}
						tx, err := engine.NewTransaction(ctx, false)
						if err != nil {
							engineCleanup()
							return errors.Wrap(err, "new read transaction")
						}
						keys, err := selectLatestPlatformManifestKeys(ctx, tx, manifestID)
						tx.Discard()
						engineCleanup()
						if err != nil {
							return err
						}
						for _, key := range keys {
							if _, err := spaceSvc.AddSpacePlugin(ctx, &s4wave_space.AddSpacePluginRequest{
								PluginId:    manifestID,
								ManifestKey: key,
							}); err != nil {
								return errors.Wrap(err, "pin space plugin")
							}
							os.Stdout.WriteString("pinned: " + manifestID + " (" + key + ")\n")
						}
						return nil
					}
					_, err = spaceSvc.AddSpacePlugin(ctx, &s4wave_space.AddSpacePluginRequest{
						PluginId:    manifestID,
						ManifestKey: manifestKey,
					})
				} else {
					_, err = spaceSvc.RemoveSpacePlugin(ctx, &s4wave_space.RemoveSpacePluginRequest{PluginId: manifestID})
				}
				if err != nil {
					return errors.Wrap(err, name+" space plugin")
				}
				os.Stdout.WriteString(verb + ": " + manifestID + "\n")
				return nil
			})
		},
	}
}

// addCatalogSpacePlugin installs manifestID in the mounted Space backed by a
// CatalogManifestRef pointing at catalogSpaceArg (following latest when
// manifestKey is empty).
func addCatalogSpacePlugin(
	ctx context.Context,
	client *sdkClient,
	sess *s4wave_session.Session,
	spaceSvc s4wave_space.SRPCSpaceResourceServiceClient,
	manifestID, catalogSpaceArg, manifestKey, verb string,
) error {
	// Resolve the catalog Space name or ID and open a World write transaction.
	catalogSpaceID, err := client.resolveSpaceID(ctx, sess, catalogSpaceArg)
	if err != nil {
		return errors.Wrap(err, "resolve catalog space")
	}
	engine, engineCleanup, err := client.accessWorldEngine(ctx, spaceSvc)
	if err != nil {
		return err
	}
	defer engineCleanup()

	// Write the CatalogManifestRef into SpaceSettings.PluginInstallations.
	tx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		return errors.Wrap(err, "new write transaction")
	}
	defer tx.Discard()
	changed, err := space_world_ops.InstallSpaceCatalogPlugin(ctx, tx, "", manifestID, catalogSpaceID, manifestKey, time.Now())
	if err != nil {
		return errors.Wrap(err, "install catalog space plugin")
	}
	if changed {
		if err := tx.Commit(ctx); err != nil {
			return errors.Wrap(err, "commit catalog plugin installation")
		}
	}
	os.Stdout.WriteString("catalog " + verb + ": " + manifestID + " <- " + catalogSpaceID + "\n")
	return nil
}

// buildPluginBackgroundCommand builds the plugin background subcommand.
func buildPluginBackgroundCommand() *cli.Command {
	var statePath string
	var sessionIdx uint
	return &cli.Command{
		Name:      "background",
		Usage:     "run a plugin in the background while the session runs",
		ArgsUsage: "<manifest-id>",
		Flags: append(clientFlags(&statePath, &sessionIdx),
			&cli.StringFlag{
				Name:    "space",
				Usage:   "space ID (auto-detected if only one space)",
				EnvVars: []string{"SPACEWAVE_SPACE"},
			},
			&cli.BoolFlag{
				Name:  "off",
				Usage: "withdraw the confirmation and stop running in the background",
			},
			&cli.BoolFlag{
				Name:  "suspend",
				Usage: "keep the confirmation but stop running in the background",
			},
		),
		Action: func(c *cli.Context) error {
			// Require the plugin's manifest ID.
			manifestID := c.Args().First()
			if manifestID == "" {
				return errors.New("manifest ID required")
			}

			// Mount the Session through the daemon.
			ctx := c.Context
			return withDaemonSession(ctx, c, statePath, sessionIdx, func(client *sdkClient, sess *s4wave_session.Session) error {
				// Resolve the Space holding the plugin.
				spaceID, err := client.resolveSpaceID(ctx, sess, c.String("space"))
				if err != nil {
					return err
				}

				// Record the choice in the Session.
				enabled, suspended := !c.Bool("off"), c.Bool("suspend")
				if !enabled && suspended {
					return errors.New("--off and --suspend are exclusive")
				}
				if err := sess.SetBackgroundPlugin(ctx, spaceID, manifestID, enabled, suspended); err != nil {
					return errors.Wrap(err, "set background plugin")
				}

				// Report the plugin's new mode.
				switch {
				case suspended:
					os.Stdout.WriteString("suspended: " + manifestID + "\n")
				case enabled:
					os.Stdout.WriteString("background: " + manifestID + "\n")
				default:
					os.Stdout.WriteString("foreground: " + manifestID + "\n")
				}
				return nil
			})
		},
	}
}
