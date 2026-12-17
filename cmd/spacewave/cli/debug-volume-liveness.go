//go:build !js

package spacewave_cli

import (
	"context"
	"encoding/hex"
	"os"
	"strconv"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/sirupsen/logrus"
)

// debugVolumeAuditArgs are the arguments of the offline liveness audit.
type debugVolumeAuditArgs struct{}

// BuildFlags returns the audit flags.
func (a *debugVolumeAuditArgs) BuildFlags() []cli.Flag {
	return nil
}

// Run audits the stopped volume and prints what the walk found.
func (a *debugVolumeAuditArgs) Run(c *cli.Context) error {
	// Audit the volume at the argument's path.
	if c.NArg() != 1 {
		return errors.New("expected one volume file argument")
	}
	path := c.Args().First()
	res, err := auditVolume(c.Context, logrus.NewEntry(logrus.New()), path)
	if err != nil {
		return err
	}

	// Print the findings.
	writeFields(os.Stdout, auditFields(path, res))
	return nil
}

// auditVolume audits the stopped volume at path.
func auditVolume(ctx context.Context, le *logrus.Entry, path string) (block_gc.AuditResult, error) {
	// Open the stopped volume and audit it.
	vol, err := openStoppedVolume(ctx, le, path, volumeReadOnly)
	if err != nil {
		return block_gc.AuditResult{}, err
	}
	defer vol.Close()
	return vol.Audit(ctx)
}

// auditFields formats an audit in the command's field table.
func auditFields(path string, res block_gc.AuditResult) [][2]string {
	// List the counts.
	fields := [][2]string{
		{"Volume", path},
		{"Stored blocks", strconv.FormatUint(res.Stored, 10)},
		{"Reached blocks", strconv.Itoa(len(res.Mark.Live))},
		{"Reached without a child list", strconv.Itoa(res.Mark.Unknown)},
		{"Absent under a live root", strconv.Itoa(res.Mark.Absent)},
		{"Absent only lapsed leases reach", strconv.Itoa(len(res.Mark.LapsedRefs))},
		{"Owed on the settle front", strconv.FormatUint(res.Owed, 10)},
		{"Holes, absent and not owed", strconv.Itoa(len(res.HoleRefs))},
		{"Absent foreign children, never born here", strconv.Itoa(len(res.ForeignRefs))},
		{"Absent peer-held children", strconv.Itoa(len(res.PeerRefs))},
		{"Absent pending children", strconv.Itoa(len(res.PendingRefs))},
		{"Holes recorded", strconv.FormatUint(res.Holes, 10)},
		{"Holes recorded only lapsed leases reach", strconv.FormatUint(res.LapsedHoles, 10)},
		{"Leaked", strconv.FormatUint(res.Leaked, 10)},
		{"Unlisted garbage", strconv.FormatUint(res.Unlisted, 10)},
		{"Live blocks queued to free", strconv.FormatUint(res.LiveQueued, 10)},
		{"Undercounted blocks", strconv.FormatUint(res.Undercount, 10)},
	}

	// List every hole and owed block, so a rehearsal compares them by
	// identity.
	fields = appendRefSample(fields, "Hole", res.HoleRefs)
	fields = appendAbsentRoots(fields, res.Mark)
	fields = appendRefSample(fields, "Owed", res.OwedRefs)

	// List the absent blocks a format 13 volume tracks, which are no holes.
	fields = appendRefSample(fields, "Foreign", res.ForeignRefs)
	fields = appendRefSample(fields, "Peer-held", res.PeerRefs)
	fields = appendRefSample(fields, "Pending", res.PendingRefs)

	// List a sample of the blocks behind each other finding.
	fields = appendRefSample(fields, "Live queued sample", res.LiveQueuedSample)
	fields = appendRefSample(fields, "Undercount sample", res.UndercountSample)
	fields = appendRefSample(fields, "Unlisted sample", res.UnlistedSample)
	return appendRefSample(fields, "Listless reached sample", res.Mark.UnknownSample)
}

// appendAbsentRoots appends each absent block of mark with the first held
// root that reaches it. It sets apart the ones a Git object ID names: a scan
// before the scanner dropped SHA-1 recorded those as children, and no block
// is ever stored under one.
func appendAbsentRoots(fields [][2]string, mark *block_gc.Mark) [][2]string {
	// List each absent block under its root.
	var gitIDs int
	for i, root := range mark.AbsentRoots {
		ref := mark.AbsentRefs[i]
		label := "Absent under root"
		if ref.GetHash().GetHashType() == hash.HashType_HashType_SHA1 {
			label = "Absent Git ID under root"
			gitIDs++
		}
		fields = append(fields, [2]string{label, ref.MarshalString() + " " + root.BucketID + " " + root.Name})
	}

	// Count the Git IDs.
	if gitIDs != 0 {
		fields = append(fields, [2]string{"Absent under a live root, Git IDs no block is stored under", strconv.Itoa(gitIDs)})
	}
	return fields
}

// debugVolumeAdoptArgs are the arguments of the offline adoption.
type debugVolumeAdoptArgs struct {
	// upgrade decides whether the open upgrades the volume's format.
	upgrade *FormatUpgrade
}

// BuildFlags returns the adopt flags.
func (a *debugVolumeAdoptArgs) BuildFlags() []cli.Flag {
	return a.upgrade.BuildFlags()
}

// Run adopts the stopped volume and prints the counts. A refusal prints the
// counts it reached before returning its error.
func (a *debugVolumeAdoptArgs) Run(c *cli.Context) error {
	// Adopt the volume at the argument's path.
	if c.NArg() != 1 {
		return errors.New("expected one volume file argument")
	}
	path := c.Args().First()
	res, err := adoptVolume(c.Context, logrus.NewEntry(logrus.New()), path, a.upgrade.StoreConfig(nil))

	// Print the counts, then report the step a refusal waits on.
	writeFields(os.Stdout, adoptFields(path, res))
	switch {
	case errors.Is(err, block_gc.ErrAdoptUnknown):
		return errors.Wrap(err, "write the missing child lists with debug ref-repair, then adopt again")
	}
	return err
}

// adoptVolume adopts the stopped volume at path, opened with the store
// configuration storeConf, nil for the default configuration. A refusal returns
// the counts the adoption reached with its error.
func adoptVolume(ctx context.Context, le *logrus.Entry, path string, storeConf *store_kvtx.Config) (block_gc.AdoptResult, error) {
	// Open the stopped volume and adopt it.
	vol, err := openStoppedVolumeMaintenance(ctx, le, path, volumeWritable, storeConf, 0)
	if err != nil {
		return block_gc.AdoptResult{}, err
	}
	defer vol.Close()
	return vol.Adopt(ctx)
}

// adoptFields formats an adoption in the command's field table.
func adoptFields(path string, res block_gc.AdoptResult) [][2]string {
	// List the counts.
	fields := [][2]string{
		{"Volume", path},
		{"Already adopted", strconv.FormatBool(res.Already)},
		{"Stored blocks", strconv.FormatUint(res.Blocks, 10)},
		{"Named roots", strconv.FormatUint(res.Roots, 10)},
		{"Blocks with a count record", strconv.FormatUint(res.Counted, 10)},
		{"Blocks queued to free", strconv.FormatUint(res.Queued, 10)},
		{"Holders naming a listless block", strconv.FormatUint(res.Unknown, 10)},
		{"Holders proven unheld", strconv.FormatUint(res.Ignored, 10)},
	}

	// List a sample of the listless blocks.
	return appendRefSample(fields, "Listless sample", res.UnknownSample)
}

// debugVolumeStateArgs are the arguments of the liveness state reader.
type debugVolumeStateArgs struct{}

// BuildFlags returns the state flags.
func (a *debugVolumeStateArgs) BuildFlags() []cli.Flag {
	return nil
}

// Run prints the liveness state record of the stopped volume.
func (a *debugVolumeStateArgs) Run(c *cli.Context) error {
	// Read the state of the volume at the argument's path.
	if c.NArg() != 1 {
		return errors.New("expected one volume file argument")
	}
	path := c.Args().First()
	st, parked, err := readVolumeState(c.Context, logrus.NewEntry(logrus.New()), path)
	if err != nil {
		return err
	}

	// Print the record, and what an Open generation's flip waits on.
	fields := stateFields(path, st.State, st.Heads, parked)
	writeFields(os.Stdout, append(fields, settleStatusFields(st, st.State.GetFrees(), false)...))
	return nil
}

// readVolumeState opens the stopped volume at path read-only and reads what the
// settle's flip checks find, its liveness state among them, and whether an Open
// generation parked any block. It reads with the collector's default grace
// period, not the one a collection passes. A file that needs a conversion or a
// format upgrade fails with volume.ErrReadOnlyUpgrade reporting its format, and
// is left as it was.
func readVolumeState(ctx context.Context, le *logrus.Entry, path string) (*block_gc.SettleStatus, bool, error) {
	// Open the volume read-only.
	vol, err := openStoppedVolume(ctx, le, path, volumeReadOnly)
	if err != nil {
		return nil, false, err
	}
	defer vol.Close()

	// Read whether the Open generation parked a block, then the flip's
	// checks.
	_, parked, err := vol.ReadLiveness(ctx)
	if err != nil {
		return nil, false, err
	}
	st, err := vol.SettleStatus(ctx, settleStatusLimit)
	return &st, parked, err
}

// stateFields formats a liveness state and its log heads in the command's
// field table.
func stateFields(path string, state *block_gc.LivenessState, heads *block_gc.LogHeads, parked bool) [][2]string {
	// List the record's fields.
	fields := [][2]string{
		{"Volume", path},
		{"Adoption", state.GetAdoption().String()},
		{"Adoption run", state.GetAdoptionRun()},
		{"Generation", state.GetGeneration().String()},
		{"Frees", strconv.FormatBool(state.GetFrees())},
		{"Frees mark", strconv.FormatUint(state.GetFreesMark(), 10)},
		{"Up sequence", strconv.FormatUint(heads.GetUpSeq(), 10)},
		{"Up cursor", strconv.FormatUint(state.GetUpCursor(), 10)},
		{"Down sequence", strconv.FormatUint(heads.GetDownSeq(), 10)},
		{"Log heads record", strconv.FormatBool(state.GetLogHeads())},
		{"Adopted at", time.UnixMilli(state.GetAdoptAtUnixMilli()).UTC().Format(time.RFC3339)},
		{"Obsolete kinds", string(state.GetObsoleteKinds())},
	}
	if state.GetGeneration() == block_gc.Generation_GENERATION_OPEN {
		fields = append(fields, [2]string{"Parked blocks", strconv.FormatBool(parked)})
	}

	// Describe a release in progress.
	if rel := state.GetRelease(); rel.SizeVT() != 0 {
		fields = append(fields,
			[2]string{"Release block", hex.EncodeToString(rel.GetBlock())},
			[2]string{"Release next", strconv.FormatUint(rel.GetNext(), 10)},
			[2]string{"Release children", strconv.FormatUint(rel.GetChildren(), 10)},
		)
	}
	return fields
}

// appendRefSample appends one labeled row per ref.
func appendRefSample(fields [][2]string, label string, refs []*block.BlockRef) [][2]string {
	// Add a row per ref.
	for _, ref := range refs {
		fields = append(fields, [2]string{label, ref.MarshalString()})
	}
	return fields
}

// newDebugVolumeAuditCommand returns the offline liveness audit command.
func newDebugVolumeAuditCommand() *cli.Command {
	args := &debugVolumeAuditArgs{}
	return &cli.Command{
		Name:      "volume-audit",
		Usage:     "walk a stopped volume from its named roots and compare the walk with its counts",
		ArgsUsage: "<volume-file>",
		Description: "Walks every block a named root reaches through child lists in one snapshot, and compares the walk " +
			"with the counts and the free queue the collector keeps. Live blocks queued to free and undercounted blocks " +
			"are errors in the counts that would free a live block; leaked and unlisted blocks are garbage the collector " +
			"does not free. An absent block the settle front holds, whose count still carries the implied holder of a " +
			"block never born, is owed: a put of it keeps every namer counted, so it is no hole. Every other absent " +
			"block a holder references is a hole, except one a format 13 volume already tracks as a foreign child " +
			"never born here, as held by a peer, or as pending its writer's put: those are counted and listed apart " +
			"and need no write-off. It lists every hole and owed block by ref. " +
			"Each absent block also prints the bucket and name of the first held root that reaches it. " +
			"An absent ref with a SHA-1 hash is a Git object ID an older scan recorded as a child, not a missing block; " +
			"those print as Absent Git ID and are counted on their own line. " +
			"It opens the volume read-only and writes nothing, so it records no hole; debug " +
			"volume-write-off and debug payload-restore run the same walk and record each hole under a live root. " +
			"It keeps the reached set in memory, so run it on a copy host. " +
			"Run it only on a stopped volume.",
		Flags:  args.BuildFlags(),
		Action: args.Run,
	}
}

// newDebugVolumeAdoptCommand returns the offline adoption command.
func newDebugVolumeAdoptCommand(upgrade *FormatUpgrade) *cli.Command {
	args := &debugVolumeAdoptArgs{upgrade: upgrade}
	return &cli.Command{
		Name:      "volume-adopt",
		Usage:     "count the holders of every block of a stopped, unadopted volume and mark it adopted",
		ArgsUsage: "<volume-file>",
		Description: "Counts each block's holders from the volume's named roots and child lists alone, writes the count " +
			"records and the free queue, and marks the volume adopted, after which its collector nets the logs and, " +
			"with frees on, frees what no root reaches. It refuses while the child lists come from a store format " +
			"before 7 until debug ref-repair verifies them, and refuses when a holder names a block stored without a " +
			"child list. An adopted volume reports Already adopted and changes nothing. Adopt a volume only once every " +
			"writer that uses it holds what it needs under named roots, and run it only on a stopped volume.",
		Flags:  args.BuildFlags(),
		Action: args.Run,
	}
}

// newDebugVolumeStateCommand returns the liveness state reader.
func newDebugVolumeStateCommand() *cli.Command {
	args := &debugVolumeStateArgs{}
	return &cli.Command{
		Name:      "volume-state",
		Usage:     "print a stopped volume's liveness state record: adoption, generation and frees",
		ArgsUsage: "<volume-file>",
		Description: "Opens the volume read-only and prints its liveness state record: the adoption and its run, " +
			"the generation, whether frees were on at the last writable open (off when the frees mark is " +
			"stale), the up and down log positions, when the adoption finished, the record kinds an obsolete " +
			"sweep still owes and any release in progress. It writes nothing. A file that needs a conversion or a format " +
			"upgrade is reported with its format and left unchanged; a file another process holds is refused.",
		Flags:  args.BuildFlags(),
		Action: args.Run,
	}
}
