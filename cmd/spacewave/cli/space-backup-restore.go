//go:build !js

package spacewave_cli

import (
	"cmp"
	"context"
	stderrors "errors"
	"io"
	"math"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/ghodss/yaml"
	"github.com/pkg/errors"
	cli_entrypoint "github.com/s4wave/spacewave/bldr/cli/entrypoint"
	default_storage "github.com/s4wave/spacewave/bldr/storage/default"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	core_session "github.com/s4wave/spacewave/core/session"
	session_controller "github.com/s4wave/spacewave/core/session/controller"
	"github.com/s4wave/spacewave/core/sobject"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	space_backup_restore "github.com/s4wave/spacewave/core/space/backup/restore"
	space_sobject "github.com/s4wave/spacewave/core/space/sobject"
	space_world_optypes "github.com/s4wave/spacewave/core/space/world/optypes"
	_ "github.com/s4wave/spacewave/core/space/world/optypes/git"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	"github.com/sirupsen/logrus"
)

// spaceBackupRestoreSummary holds the structured outcome of a space backup
// restore or dry-run validation.
type spaceBackupRestoreSummary struct {
	// DryRun reports whether the command validated without mutating state.
	DryRun bool
	// SpaceID is the ID of the newly created Space, empty on dry run.
	SpaceID string
	// SpaceName is the name of the restored Space.
	SpaceName string
	// StatePath is the target Spacewave state directory.
	StatePath string
	// SnapshotKey is the restored snapshot path below the backup prefix.
	SnapshotKey string
	// Seqno is the restored World checkpoint sequence number.
	Seqno uint64
	// WorldRootRef is the marshaled BlockRef of the restored World root.
	WorldRootRef string
	// ObjectsRestored is the count of non-Secret World objects imported.
	ObjectsRestored int
	// BlocksRestored is the count of unique blocks written into the target Space.
	BlocksRestored int
	// QuadsRestored is the count of World graph quads imported.
	QuadsRestored int
	// SealedSecrets is the count of sealed Secrets stored in the snapshot.
	SealedSecrets int
	// SecretsRestored is the count of Secrets recreated in the target Space.
	SecretsRestored int
	// SecretsSkipped is the count of Secrets skipped (by --skip-secrets or
	// because they were unauthorized at backup time).
	SecretsSkipped int
	// UnresolvedRefs is the count of refs found only in the bytes of restored
	// blocks that the backup lacks.
	UnresolvedRefs int
	// SkipSecrets reports whether --skip-secrets was requested.
	SkipSecrets bool
}

// spaceBackupRestoreArgs holds the flags and runtime seams for spacewave space
// backup restore.
type spaceBackupRestoreArgs struct {
	// parentStatePath carries the state path inherited from the space command.
	parentStatePath *string
	// parentSessionIdx carries the session index inherited from the space command.
	parentSessionIdx *uint

	// statePath overrides the target state directory when passed on restore.
	statePath string
	// sessionIdx overrides the target session index when passed on restore.
	sessionIdx uint
	// name names the newly created Space (defaults to restored-<source-space-id>).
	name string
	// dryRun validates and prints what would be restored without mutating state.
	dryRun bool
	// skipSecrets restores the World without recreating nested Secrets.
	skipSecrets bool
	// output selects the output format: text, json, or yaml.
	output string

	// loc holds the shared backup location, selection, and identity flags.
	loc FsRestoreArgs
	// out receives command output (defaults to c.App.Writer or os.Stdout).
	out io.Writer
}

// newSpaceBackupRestoreCommand builds the space backup restore subcommand.
func newSpaceBackupRestoreCommand(statePath *string, sessionIdx *uint) *cli.Command {
	args := &spaceBackupRestoreArgs{
		parentStatePath:  statePath,
		parentSessionIdx: sessionIdx,
	}
	return args.command()
}

// command constructs the cli.Command bound to a.
func (a *spaceBackupRestoreArgs) command() *cli.Command {
	return &cli.Command{
		Name:  "restore",
		Usage: "restore an entire Space backup into a local state directory",
		Description: "Reads an encrypted Space backup on Google Drive, S3, SFTP or FTPS\n" +
			"strictly read-only and rehydrates a fresh writable Space (UnixFS trees,\n" +
			"Git repositories, World objects, and sealed Secrets) into --state-path.\n" +
			"Works on both a brand-new empty --state-path with no running daemon and\n" +
			"an existing state directory. Set one location: --gdrive-folder-id,\n" +
			"--s3-bucket, --sftp-host or --ftps-host, and select the backup with\n" +
			"--space or --prefix and --identity.",
		Flags:  a.BuildFlags(),
		Action: a.Run,
	}
}

// BuildFlags returns the target, backup selection, identity, and location flags
// for space backup restore.
func (a *spaceBackupRestoreArgs) BuildFlags() []cli.Flag {
	flags := append(
		clientFlags(&a.statePath, &a.sessionIdx),
		&cli.StringFlag{
			Name:        "name",
			Usage:       "name for the restored Space (default: restored-<source-space-id>)",
			Destination: &a.name,
		},
		&cli.BoolFlag{
			Name:        "dry-run",
			Usage:       "unseal and validate the snapshot without creating a Space or mutating --state-path",
			Destination: &a.dryRun,
		},
		&cli.BoolFlag{
			Name:        "skip-secrets",
			Usage:       "restore the World without recreating nested Secrets",
			Destination: &a.skipSecrets,
		},
		&cli.StringFlag{
			Name:        "output",
			Aliases:     []string{"o"},
			EnvVars:     []string{"SPACEWAVE_OUTPUT"},
			Usage:       "output format (text/json/yaml)",
			Value:       "text",
			Destination: &a.output,
		},
	)
	return append(flags, a.loc.BuildLocationFlags(true)...)
}

// Run mounts the backup read-only, validates it, and either prints the dry-run
// summary or rehydrates a fresh writable Space into the resolved state path.
func (a *spaceBackupRestoreArgs) Run(c *cli.Context) error {
	// Validate arguments and output format before contacting any remote store.
	if c.NArg() != 0 {
		return errors.New("unexpected positional arguments; use flags to select the backup and target")
	}
	format := cmp.Or(a.output, "text")
	if format != "text" && format != "json" && format != "yaml" {
		return errors.Errorf("unsupported output format: %s", format)
	}
	out := a.outputWriter(c)

	// Resolve the target state path, backup prefix, Space name, and identity.
	resolvedStatePath, err := a.resolveTargetStatePath(c)
	if err != nil {
		return err
	}
	prefix, err := a.loc.backupPrefix()
	if err != nil {
		return err
	}
	spaceName := cmp.Or(strings.TrimSpace(a.name), defaultRestoredSpaceName(a.loc.spaceID, prefix))
	unseal, err := a.loc.readIdentity()
	if err != nil {
		return err
	}

	// Connect to the backup location strictly read-only and mount the snapshot.
	ctx := c.Context
	objects, bucket, closeObjects, err := a.loc.openLocation(ctx)
	if err != nil {
		return err
	}
	defer closeObjects()
	le := quietRestoreLogger()
	mounted, err := space_backup_restore.Mount(ctx, le, objects, bucket, prefix, a.loc.snapshot, unseal)
	if err != nil {
		return err
	}
	defer func() {
		_ = mounted.Close()
	}()

	// Populate the snapshot metadata shared by dry-run and real restore summaries.
	snap := mounted.Snapshot()
	summary := spaceBackupRestoreSummary{
		DryRun:        a.dryRun,
		SpaceName:     spaceName,
		StatePath:     resolvedStatePath,
		SnapshotKey:   mounted.IndexKey(),
		Seqno:         snap.GetWorld().GetSeqno(),
		WorldRootRef:  snap.GetWorld().GetRootRef().GetRootRef().MarshalString(),
		SealedSecrets: len(snap.GetSecrets()),
		SkipSecrets:   a.skipSecrets,
	}
	if a.dryRun {
		summary.SecretsSkipped = len(mounted.SkippedSecrets())
		if a.skipSecrets {
			summary.SecretsSkipped += len(snap.GetSecrets())
		}
		return writeSpaceBackupRestoreSummary(out, format, summary)
	}

	// Rehydrate into the running daemon when addressed or holding the state lease,
	// otherwise open a standalone local provider directly in resolvedStatePath.
	sessIdx, sessIdxSet := a.resolveSessionIndex(c)
	res, err := a.rehydrateIntoStatePath(ctx, c, le, resolvedStatePath, sessIdx, sessIdxSet, spaceName, mounted)
	if err != nil {
		return err
	}

	// Populate the completed restore counts and print the summary.
	summary.SpaceID = res.SpaceID
	summary.ObjectsRestored = res.ObjectsCopied
	summary.BlocksRestored = res.BlocksCopied
	summary.QuadsRestored = res.QuadsCopied
	summary.SecretsRestored = len(res.SecretsRestored)
	summary.SecretsSkipped = len(res.SkippedSecrets)
	if a.skipSecrets {
		summary.SecretsSkipped += len(snap.GetSecrets())
	}

	// Name the refs the backup lacks.
	summary.UnresolvedRefs = len(res.UnresolvedRefs)
	for _, ref := range res.UnresolvedRefs {
		le.WithField("ref", ref).Warn("restored data may name a block the backup lacks")
	}
	return writeSpaceBackupRestoreSummary(out, format, summary)
}

// rehydrateIntoStatePath chooses between connecting to a running daemon and
// opening a standalone local provider directly in statePath.
func (a *spaceBackupRestoreArgs) rehydrateIntoStatePath(
	ctx context.Context,
	c *cli.Context,
	le *logrus.Entry,
	statePath string,
	sessIdx uint,
	sessIdxSet bool,
	spaceName string,
	mounted *space_backup_restore.MountedBackup,
) (*space_backup_restore.RehydrateResult, error) {
	// Honor explicit --socket-path or --remote-daemon by connecting to the daemon.
	remoteDaemon, _ := lineageFlagValue(c, "remote-daemon")
	if effectiveSocketPath(c, "") != "" || remoteDaemon != "" {
		return a.rehydrateViaDaemon(ctx, c, statePath, sessIdx, spaceName, mounted)
	}

	// Ensure the state directory exists and attempt to claim the runtime lease.
	if err := os.MkdirAll(statePath, 0o700); err != nil {
		return nil, errors.Wrap(err, "create state directory")
	}
	lease, err := acquireStatePathLease(ctx, le, statePath, false)
	if err != nil {
		if _, held := stderrors.AsType[*StatePathLeaseHeldError](err); held {
			return a.rehydrateViaDaemon(ctx, c, statePath, sessIdx, spaceName, mounted)
		}
		return nil, err
	}
	defer func() {
		_ = lease.release()
	}()
	return a.rehydrateStandalone(ctx, le, statePath, sessIdx, sessIdxSet, spaceName, mounted)
}

// rehydrateStandalone boots a standalone native bus and local provider directly
// in statePath, creates a local account if none exists, runs RehydrateSpace,
// and closes every volume cleanly before returning.
func (a *spaceBackupRestoreArgs) rehydrateStandalone(
	ctx context.Context,
	le *logrus.Entry,
	statePath string,
	sessIdx uint,
	sessIdxSet bool,
	spaceName string,
	mounted *space_backup_restore.MountedBackup,
) (*space_backup_restore.RehydrateResult, error) {
	// Open the native CLI bus in statePath using the same volume layout as serve.
	cliBus, err := cli_entrypoint.BuildCliBus(ctx, le, projectID, statePath, nil)
	if err != nil {
		return nil, errors.Wrap(err, "open local state directory")
	}
	defer cliBus.Release()
	b := cliBus.GetBus()

	// Register the Session catalog, Space SharedObject, optypes, and local provider.
	cliBus.RegisterFactories(func(b bus.Bus) []controller.Factory {
		return []controller.Factory{
			session_controller.NewFactory(b),
			provider_local.NewFactory(b),
			space_sobject.NewFactory(b),
			space_world_optypes.NewFactory(b),
		}
	})
	for _, conf := range []config.Config{
		&session_controller.Config{VolumeId: cliBus.GetVolume().GetID()},
		&space_sobject.Config{},
		&provider_local.Config{
			ProviderId: provider_local.ProviderID,
			PeerId:     cliBus.GetVolume().GetPeerID().String(),
			StorageId:  default_storage.StorageID,
		},
	} {
		_, ref, err := b.AddDirective(ctx, resolver.NewLoadControllerWithConfig(conf), nil)
		if err != nil {
			return nil, errors.Wrap(err, "start local state controller")
		}
		defer ref.Release()
	}

	// Look up the local provider and Session catalog controller.
	provIface, provRef, err := provider.ExLookupProvider(ctx, b, provider_local.ProviderID, false, nil)
	if err != nil {
		return nil, errors.Wrap(err, "lookup local provider")
	}
	defer provRef.Release()
	localProv, ok := provIface.(*provider_local.Provider)
	if !ok {
		return nil, errors.New("unexpected local provider type")
	}
	sessionCtrl, sessCtrlRef, err := core_session.ExLookupSessionController(ctx, b, "", false, nil)
	if err != nil {
		return nil, errors.Wrap(err, "lookup session controller")
	}
	defer sessCtrlRef.Release()

	// Resolve an existing local account or initialize one on an empty state path.
	accountID, err := resolveOrCreateLocalAccount(ctx, sessionCtrl, localProv, sessIdx, sessIdxSet)
	if err != nil {
		return nil, err
	}
	accIface, accRel, err := localProv.AccessProviderAccount(ctx, accountID, nil)
	if err != nil {
		return nil, errors.Wrap(err, "access local provider account")
	}
	defer accRel()
	soFeature, err := sobject.GetSharedObjectProviderAccountFeature(ctx, accIface)
	if err != nil {
		return nil, errors.Wrap(err, "get shared object provider feature")
	}

	// Rehydrate the full Space World and sealed Secrets into the local account.
	return space_backup_restore.RehydrateSpace(ctx, mounted, space_backup_restore.RehydrateOptions{
		Bus:                  b,
		SharedObjectProvider: soFeature,
		SpaceName:            spaceName,
		OwnerType:            sobject.OwnerTypeAccount,
		OwnerID:              accountID,
		SkipSecrets:          a.skipSecrets,
	})
}

// rehydrateViaDaemon connects to a running daemon, creates a fresh Space under
// the selected Session, and imports the snapshot over the Space's World engine
// and Secret RPCs.
func (a *spaceBackupRestoreArgs) rehydrateViaDaemon(
	ctx context.Context,
	c *cli.Context,
	statePath string,
	sessIdx uint,
	spaceName string,
	mounted *space_backup_restore.MountedBackup,
) (*space_backup_restore.RehydrateResult, error) {
	// Connect to the running daemon and mount the target Session.
	client, err := connectDaemonFromContext(ctx, c, statePath)
	if err != nil {
		return nil, err
	}
	defer client.close()
	sess, err := client.mountSession(ctx, sessionIndex32(sessIdx))
	if err != nil {
		return nil, err
	}
	defer sess.Release()

	// Create and mount the fresh Space.
	created, err := sess.CreateSpace(ctx, &s4wave_session.CreateSpaceRequest{SpaceName: spaceName})
	if err != nil {
		return nil, errors.Wrap(err, "create restored space")
	}
	spaceID := created.GetSharedObjectRef().GetProviderResourceRef().GetId()
	spaceSvc, releaseSpace, err := client.mountSpace(ctx, sess, spaceID)
	if err != nil {
		return nil, err
	}
	defer releaseSpace()

	// Access the writable World engine of the mounted Space.
	engine, releaseEngine, err := client.accessWorldEngine(ctx, spaceSvc)
	if err != nil {
		return nil, err
	}
	defer releaseEngine()

	// Rehydrate the World objects, quads, and Secrets through the daemon's APIs.
	return space_backup_restore.RehydrateSpace(ctx, mounted, space_backup_restore.RehydrateOptions{
		TargetEngine:  engine,
		TargetSpaceID: spaceID,
		SkipSecrets:   a.skipSecrets,
		CreateSecret: func(ctx context.Context, entry *space_backup.SecretBackupEntry) error {
			payload := entry.GetPayload()
			_, err := spaceSvc.CreateSecret(ctx, &s4wave_space.CreateSecretRequest{
				ObjectKey:   entry.GetObjectKey(),
				DisplayName: entry.GetDisplayName(),
				Kind:        entry.GetKind(),
				ContentType: payload.GetContentType(),
				Value:       payload.GetValue(),
			})
			return err
		},
	})
}

// resolveTargetStatePath resolves the target state directory from --state-path
// on this command, inherited parent flags, or the default state path.
func (a *spaceBackupRestoreArgs) resolveTargetStatePath(c *cli.Context) (string, error) {
	fallback := a.statePath
	if fallback == "" && a.parentStatePath != nil {
		fallback = *a.parentStatePath
	}
	return resolveStatePathFromContext(c, fallback)
}

// resolveSessionIndex returns the effective session index and whether the user
// explicitly set --session-index on this command or a parent command.
func (a *spaceBackupRestoreArgs) resolveSessionIndex(c *cli.Context) (uint, bool) {
	// Prefer an explicit --session-index flag anywhere in the command lineage.
	for _, ctx := range c.Lineage() {
		if hasLocalFlag(ctx, "session-index") && ctx.IsSet("session-index") {
			return ctx.Uint("session-index"), true
		}
	}
	if a.sessionIdx != 0 {
		return a.sessionIdx, false
	}
	if a.parentSessionIdx != nil && *a.parentSessionIdx != 0 {
		return *a.parentSessionIdx, false
	}
	return 1, false
}

// outputWriter returns the writer for command output.
func (a *spaceBackupRestoreArgs) outputWriter(c *cli.Context) io.Writer {
	if a.out != nil {
		return a.out
	}
	if c != nil && c.App != nil && c.App.Writer != nil {
		return c.App.Writer
	}
	return os.Stdout
}

// resolveOrCreateLocalAccount selects an existing local account from
// sessionCtrl (honoring sessIdx when explicitly set) or creates and registers a
// new local account and Session on an empty state path.
func resolveOrCreateLocalAccount(
	ctx context.Context,
	sessionCtrl core_session.SessionController,
	localProv *provider_local.Provider,
	sessIdx uint,
	sessIdxSet bool,
) (string, error) {
	// When --session-index was explicitly passed, require that exact local Session.
	if sessIdxSet {
		entry, err := sessionCtrl.GetSessionByIdx(ctx, sessionIndex32(sessIdx))
		if err != nil {
			return "", errors.Wrapf(err, "lookup session %d", sessIdx)
		}
		ref := entry.GetSessionRef().GetProviderResourceRef()
		if ref.GetProviderId() != provider_local.ProviderID {
			return "", errors.Errorf("session %d uses provider %q; standalone restore requires a local session or a running daemon", sessIdx, ref.GetProviderId())
		}
		return ref.GetProviderAccountId(), nil
	}

	// Reuse the selected or first existing local Session when present.
	entries, err := sessionCtrl.ListSessions(ctx)
	if err != nil {
		return "", errors.Wrap(err, "list sessions")
	}
	var firstLocal string
	for _, entry := range entries {
		ref := entry.GetSessionRef().GetProviderResourceRef()
		if ref.GetProviderId() != provider_local.ProviderID {
			continue
		}
		if uint(entry.GetSessionIndex()) == sessIdx {
			return ref.GetProviderAccountId(), nil
		}
		if firstLocal == "" {
			firstLocal = ref.GetProviderAccountId()
		}
	}
	if firstLocal != "" {
		return firstLocal, nil
	}

	// Create and register a fresh local account and Session on a brand-new state path.
	sessRef, err := localProv.CreateLocalAccountAndSession(ctx, "")
	if err != nil {
		return "", errors.Wrap(err, "create local account")
	}
	meta := &core_session.SessionMetadata{
		ProviderDisplayName: "Local",
		ProviderId:          sessRef.GetProviderResourceRef().GetProviderId(),
		ProviderAccountId:   sessRef.GetProviderResourceRef().GetProviderAccountId(),
		CreatedAt:           time.Now().UnixMilli(),
	}
	if _, err := sessionCtrl.RegisterSession(ctx, sessRef, meta); err != nil {
		return "", errors.Wrap(err, "register local session")
	}
	return sessRef.GetProviderResourceRef().GetProviderAccountId(), nil
}

// defaultRestoredSpaceName builds the default restored Space name from --space
// or --prefix.
func defaultRestoredSpaceName(spaceID, prefix string) string {
	// Prefer the explicit --space ID when provided.
	if trimmed := strings.TrimSpace(spaceID); trimmed != "" {
		return "restored-" + trimmed
	}

	// Fall back to the trailing segment of --prefix.
	trimmed := strings.Trim(strings.TrimSpace(prefix), "/")
	trimmed = strings.TrimPrefix(trimmed, "space-backups/")
	if seg := path.Base(trimmed); seg != "" && seg != "." && seg != "/" {
		return "restored-" + seg
	}
	return "restored-space"
}

// writeSpaceBackupRestoreSummary formats s as text, json, or yaml and writes it
// to out.
func writeSpaceBackupRestoreSummary(out io.Writer, format string, s spaceBackupRestoreSummary) error {
	// Emit structured JSON or YAML when requested.
	if format == "json" || format == "yaml" {
		buf, ms := newMarshalBuf()
		ms.WriteObjectStart()
		more := false
		writeJSONBoolField(ms, &more, "dry_run", s.DryRun)
		writeJSONStringFieldIf(ms, &more, "space_id", s.SpaceID)
		writeJSONStringField(ms, &more, "space_name", s.SpaceName)
		writeJSONStringField(ms, &more, "state_path", s.StatePath)
		writeJSONStringField(ms, &more, "snapshot_key", s.SnapshotKey)
		writeJSONUint64Field(ms, &more, "seqno", s.Seqno)
		writeJSONStringField(ms, &more, "world_root_ref", s.WorldRootRef)
		writeJSONInt32Field(ms, &more, "objects_restored", clampInt32(s.ObjectsRestored))
		writeJSONInt32Field(ms, &more, "blocks_restored", clampInt32(s.BlocksRestored))
		writeJSONInt32Field(ms, &more, "quads_restored", clampInt32(s.QuadsRestored))
		writeJSONInt32Field(ms, &more, "sealed_secrets", clampInt32(s.SealedSecrets))
		writeJSONInt32Field(ms, &more, "secrets_restored", clampInt32(s.SecretsRestored))
		writeJSONInt32Field(ms, &more, "secrets_skipped", clampInt32(s.SecretsSkipped))
		writeJSONInt32Field(ms, &more, "unresolved_refs", clampInt32(s.UnresolvedRefs))
		writeJSONBoolField(ms, &more, "skip_secrets", s.SkipSecrets)
		ms.WriteObjectEnd()
		if format == "yaml" {
			yamlData, err := yaml.JSONToYAML(buf.Bytes())
			if err != nil {
				return errors.Wrap(err, "convert json to yaml")
			}
			_, err = out.Write(yamlData)
			return err
		}
		_, err := out.Write(append(buf.Bytes(), '\n'))
		return err
	}

	// Render the dry-run validation summary in plain text.
	if s.DryRun {
		pairs := [][2]string{
			{"Mode", "dry-run (no Space created, state path unchanged)"},
			{"Space Name", s.SpaceName},
			{"State Path", s.StatePath},
			{"Snapshot", s.SnapshotKey},
			{"Seqno", strconv.FormatUint(s.Seqno, 10)},
			{"World Root", s.WorldRootRef},
			{"Sealed Secrets", strconv.Itoa(s.SealedSecrets)},
		}
		if s.SecretsSkipped > 0 {
			pairs = append(pairs, [2]string{"Secrets Skipped", strconv.Itoa(s.SecretsSkipped)})
		}
		writeFields(out, pairs)
		return nil
	}

	// Render the completed restore summary with a next-step hint.
	pairs := [][2]string{
		{"Space ID", s.SpaceID},
		{"Space Name", s.SpaceName},
		{"State Path", s.StatePath},
		{"Snapshot", s.SnapshotKey},
		{"Seqno", strconv.FormatUint(s.Seqno, 10)},
		{"Objects Restored", strconv.Itoa(s.ObjectsRestored)},
		{"Blocks Restored", strconv.Itoa(s.BlocksRestored)},
		{"Quads Restored", strconv.Itoa(s.QuadsRestored)},
		{"Secrets Restored", strconv.Itoa(s.SecretsRestored)},
		{"Secrets Skipped", strconv.Itoa(s.SecretsSkipped)},
	}
	if s.UnresolvedRefs > 0 {
		pairs = append(pairs, [2]string{"Unresolved Refs", strconv.Itoa(s.UnresolvedRefs)})
	}
	writeFields(out, pairs)
	_, err := io.WriteString(out, "\nNext: spacewave --state-path "+s.StatePath+" serve\n")
	return err
}

// clampInt32 converts a non-negative count to int32 without overflow.
func clampInt32(n int) int32 {
	if n <= 0 {
		return 0
	}
	if n > math.MaxInt32 {
		return math.MaxInt32
	}
	return int32(n) //nolint:gosec // n is bounded to [0, math.MaxInt32].
}

// quietRestoreLogger returns a warn-level logger so standalone controller
// startup does not clutter CLI output.
func quietRestoreLogger() *logrus.Entry {
	logger := logrus.New()
	logger.SetLevel(logrus.WarnLevel)
	return logrus.NewEntry(logger)
}
