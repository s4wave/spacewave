//go:build !js

package spacewave_cli

import (
	"bufio"
	"cmp"
	"context"
	stderrors "errors"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/dustin/go-humanize"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/s4db"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
)

// debugVolumeRootUsageArgs holds the inputs of a root usage measure.
type debugVolumeRootUsageArgs struct {
	// refs is the optional file of B58 refs to measure, each optionally
	// followed by a tab and a label, and another tab and a group.
	refs string
}

// BuildFlags returns the refs flag.
func (a *debugVolumeRootUsageArgs) BuildFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:        "refs",
			Usage:       "file of B58 refs to measure too, one per line, optionally followed by a tab and a label, then a tab and a group",
			Destination: &a.refs,
		},
	}
}

// Run measures the volume file named by the one argument.
func (a *debugVolumeRootUsageArgs) Run(c *cli.Context) error {
	if c.NArg() != 1 {
		return errors.New("expected one volume file argument")
	}
	return a.measure(c.Context, c.Args().First(), c.App.Writer)
}

// measure reads the refs, measures the volume in one read-only snapshot and
// prints the report.
func (a *debugVolumeRootUsageArgs) measure(ctx context.Context, path string, out io.Writer) (err error) {
	// Parse the refs before a scan that can take minutes.
	refs, err := readUsageRefs(a.refs)
	if err != nil {
		return err
	}

	// Open the file read-only, beside any daemon that has it open.
	db, err := s4db.Open(path, s4db.Options{ReadOnly: true})
	if err != nil {
		return errors.Wrap(err, "open volume")
	}
	defer func() { err = stderrors.Join(err, db.Close()) }()
	ktx, err := db.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer ktx.Discard()

	// Read each stored block's size from the index, never its bytes, in the
	// snapshot the liveness records read.
	prefix := store_kvkey.NewDefaultKVKey().GetBlockFullPrefix()
	var skipped uint64
	stored := func(ctx context.Context, fn func(ref *block.BlockRef, size uint64) error) error {
		return ktx.(*s4db.Tx).ScanPrefixLens(ctx, prefix, func(k []byte, n int) error {
			ref := &block.BlockRef{}
			if ref.UnmarshalVT(k[len(prefix):]) != nil || ref.GetHash().Validate() != nil {
				skipped++
				return nil
			}
			return fn(ref, uint64(n)) //nolint:gosec // value lengths are never negative.
		})
	}
	start := time.Now()
	usage, err := block_gc.MeasureRoots(ctx, volume_kvtx.OpenRecords(ktx), stored, refs, start)
	if err != nil {
		return err
	}
	return writeRootUsage(out, usage, skipped, time.Since(start))
}

// readUsageRefs parses the refs file at path, or returns nil for no path.
// A line holds a B58 ref, optionally a tab and a label, and optionally another
// tab and a group. Blank lines and lines starting with # are skipped.
func readUsageRefs(path string) (refs []block_gc.UsageRef, err error) {
	// Open the file unless no path was given.
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { err = stderrors.Join(err, f.Close()) }()

	// Parse each line's ref, label and group.
	scan := bufio.NewScanner(f)
	for line := 1; scan.Scan(); line++ {
		text := strings.TrimSpace(scan.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		field, rest, _ := strings.Cut(text, "\t")
		label, group, _ := strings.Cut(rest, "\t")
		ref, err := block.UnmarshalBlockRefB58(field)
		if err != nil {
			return nil, errors.Wrapf(err, "refs line %d", line)
		}
		refs = append(refs, block_gc.UsageRef{Label: cmp.Or(strings.TrimSpace(label), field), Group: strings.TrimSpace(group), Ref: ref})
	}
	return refs, scan.Err()
}

// rootUsageHeader names the columns of the report's rows.
const rootUsageHeader = "kind\tbucket\tname\tlease\ttarget\tblocks\tbytes\tbig bytes\tabsent\tonly blocks\tonly bytes\n"

// writeRootUsage prints one row per bucket and per named group of refs, each
// largest first, per root and per ref, then the Volume's totals as comment
// lines.
func writeRootUsage(out io.Writer, u *block_gc.RootUsage, skipped uint64, took time.Duration) error {
	// Print the buckets by the bytes their roots reach.
	rows := []string{rootUsageHeader}
	buckets := slices.Clone(u.Buckets)
	slices.SortStableFunc(buckets, func(a, b block_gc.UsageBucket) int {
		return cmp.Compare(b.Tally.Reached.Bytes, a.Tally.Reached.Bytes)
	})
	for _, b := range buckets {
		rows = append(rows, usageRow("bucket", b.BucketID, strconv.Itoa(b.Roots)+" roots", "", "", b.Tally))
	}

	// Print the groups of refs the same way, when any ref names one.
	if slices.ContainsFunc(u.RefGroups, func(g block_gc.UsageRefGroup) bool { return g.Group != "" }) {
		groups := slices.Clone(u.RefGroups)
		slices.SortStableFunc(groups, func(a, b block_gc.UsageRefGroup) int {
			return cmp.Compare(b.Tally.Reached.Bytes, a.Tally.Reached.Bytes)
		})
		for _, g := range groups {
			rows = append(rows, usageRow("group", usageText(g.Group), strconv.Itoa(g.Refs)+" refs", "", "", g.Tally))
		}
	}

	// Print each root with its lease and target, then each ref.
	for _, r := range u.Roots {
		lease, target := r.LeaseState.String(), r.Target.MarshalString()
		if r.Lease != "" {
			lease += " " + r.Lease
		}
		if r.Attested {
			target = "attested " + target
		}
		rows = append(rows, usageRow("root", r.BucketID, usageText(r.Name), lease, target, r.Tally))
	}
	for _, r := range u.Refs {
		rows = append(rows, usageRow("ref", "", usageText(r.Label), "", r.Ref.MarshalString(), r.Tally))
	}

	// Print what the refs reach together, then the Volume's totals.
	if len(u.Refs) != 0 {
		rows = append(rows, "# refs together: "+usageBytes(u.RefsTotal.Reached)+"; not stored: "+
			strconv.FormatUint(u.RefsTotal.Absent, 10)+" blocks\n")
	}
	rows = append(rows,
		"# stored: "+usageBytes(u.Stored)+"\n",
		"# reached by a root: "+usageBytes(u.Reached)+"; by more than one bucket: "+usageBytes(u.Shared)+"\n",
		"# stored, no root reaches: "+usageBytes(u.Unreached)+"; "+strconv.FormatUint(u.UnreachedListed, 10)+" with a child list\n",
		"# reached, not stored: "+strconv.FormatUint(u.Absent, 10)+" blocks\n",
		"# roots: "+strconv.Itoa(len(u.Roots))+" in "+strconv.Itoa(len(u.Buckets))+" buckets; child lists: "+
			strconv.FormatUint(u.Lists, 10)+" with "+strconv.FormatUint(u.Edges, 10)+" entries; block keys skipped: "+
			strconv.FormatUint(skipped, 10)+"\n",
		"# measured in "+took.Round(time.Millisecond).String()+"\n",
	)
	_, err := io.WriteString(out, strings.Join(rows, ""))
	return err
}

// usageRow formats one tab-separated row of the report.
func usageRow(kind, bucket, name, lease, target string, t block_gc.UsageTally) string {
	return strings.Join([]string{
		kind, bucket, name, lease, target,
		strconv.FormatUint(t.Reached.Blocks, 10), strconv.FormatUint(t.Reached.Bytes, 10),
		strconv.FormatUint(t.Reached.BigBytes, 10), strconv.FormatUint(t.Absent, 10),
		strconv.FormatUint(t.Only.Blocks, 10), strconv.FormatUint(t.Only.Bytes, 10),
	}, "\t") + "\n"
}

// usageBytes formats a block count with its bytes and big bytes.
func usageBytes(b block_gc.BlockBytes) string {
	return strconv.FormatUint(b.Blocks, 10) + " blocks, " + humanize.IBytes(b.Bytes) +
		" (" + humanize.IBytes(b.BigBytes) + " in blocks of 256 KiB or more)"
}

// usageText returns s as is when it fits one cell, or quoted otherwise.
func usageText(s string) string {
	if strconv.CanBackquote(s) && !strings.ContainsRune(s, '\t') {
		return s
	}
	return strconv.QuoteToASCII(s)
}

// newDebugVolumeRootUsageCommand returns the read-only root usage measure.
func newDebugVolumeRootUsageCommand() *cli.Command {
	args := &debugVolumeRootUsageArgs{}
	return &cli.Command{
		Name:      "volume-root-usage",
		Usage:     "attribute a volume file's stored bytes to the named roots and buckets that reach them",
		ArgsUsage: "<volume-file>",
		Description: "Reads an s4db volume file in one read-only snapshot. It may run beside the daemon " +
			"that has the volume open. It reads the stored blocks' sizes from the index, never their bytes, " +
			"then walks the child lists from every named root and every ref in --refs. " +
			"Each row counts the stored blocks and bytes a root, a bucket, a ref or a group of refs reaches, and the part " +
			"no other root, bucket, ref or group reaches. Its graph takes about 60 bytes per block and 12 per list entry; " +
			"a volume of 6.7 million blocks took 3 minutes and peaked at a 2.4 GB footprint. It writes nothing.",
		Flags:  args.BuildFlags(),
		Action: args.Run,
	}
}
