//go:build !js

package spacewave_cli

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	storage_native "github.com/s4wave/spacewave/bldr/storage/native"
	cli_frees "github.com/s4wave/spacewave/cmd/spacewave/cli/frees"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/refscan"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/sirupsen/logrus"
)

// CollectorFrees selects the Volumes whose collector frees unreachable blocks.
// The choice persists in the state root's intent file (cli_frees.Intent):
// serve's --collector-frees adds a Volume to it and --collector-frees-off
// removes one, and every serve start applies the file, so a start without
// the flags, such as a client's autostart, keeps the last choice. The file
// also records the online front proof (--collector-verify-online), which a
// Volume holding unverified lists needs before it frees anything. Serve loads
// the intent before it builds the bus, and ConfigureVolume reads it as each
// Volume opens. Offline plugin imports preserve the recorded switch without
// running sweeps. Other opens default to frees off. The Volume records the switch: an
// open that turns frees on returns it to unadopted, so it counts every holder
// again before its first free, and an open with frees off turns them off.
type CollectorFrees struct {
	// volumes are the Volumes this start adds, each as its file name without
	// the extension.
	volumes cli.StringSlice
	// off are the Volumes this start removes.
	off cli.StringSlice
	// trustListed takes a source's recorded refs as read from content, as
	// block.SetTrustListedRefs describes.
	trustListed bool
	// keepUnreferenced turns the added Volumes' reference scan off, as
	// store_kvtx.Config.CollectorKeepUnreferenced describes.
	keepUnreferenced bool
	// recountOnRewrite makes the added Volumes recount where they would log
	// ups, as store_kvtx.Config.CollectorRecountOnRewrite describes.
	recountOnRewrite bool
	// peerHeldPending makes the added Volumes land an absent child its writer
	// declares held by peers as pending, as
	// store_kvtx.Config.CollectorPeerHeldPending describes.
	peerHeldPending bool
	// verifyOnline records the online front proof for later starts, and
	// verifyOnlineOff clears it.
	verifyOnline, verifyOnlineOff bool

	// preserveOnImport is set before the import command builds its local bus.
	preserveOnImport bool
	// root is the state root Load read the intent from, empty before Load.
	root string
	// intent is the applied intent, nil before Load. It does not change
	// after Load, so ConfigureVolume reads it without a lock.
	intent *cli_frees.Intent
}

// recountOnRewriteFlag names the rollback to recounting where a Volume would
// log ups, on serve and on the commands that write a stopped Volume.
const recountOnRewriteFlag = "collector-recount-on-rewrite"

// rewriteRecount is the recount rollback of a command that writes a stopped
// Volume, as serve's --collector-recount-on-rewrite is for the Volumes it
// frees, so a Volume rolled back on serve writes by the same rule offline.
type rewriteRecount struct {
	// on is the operator's choice.
	on bool
}

// flag returns the rollback flag.
func (r *rewriteRecount) flag() cli.Flag {
	return &cli.BoolFlag{
		Name: recountOnRewriteFlag,
		Usage: "recount the volume when a list gains a child or a released block regains a holder, the old behavior, " +
			"instead of logging the children's holders, as serve's flag of the same name does",
		Destination: &r.on,
	}
}

// storeConfig sets the rollback on conf, a config FormatUpgrade.StoreConfig
// returned, and returns it.
func (r *rewriteRecount) storeConfig(conf *store_kvtx.Config) *store_kvtx.Config {
	conf.CollectorRecountOnRewrite = r.on
	return conf
}

// NewCollectorFrees constructs a CollectorFrees selecting no Volume.
func NewCollectorFrees() *CollectorFrees {
	return &CollectorFrees{}
}

// BuildFlags returns the flags that edit the intent.
func (f *CollectorFrees) BuildFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringSliceFlag{
			Name: "collector-frees",
			Usage: "free unreachable blocks on the named volume (its file name without .s4wave), " +
				"recorded in the state root so later starts keep it; --collector-frees-off turns it off",
			Destination: &f.volumes,
		},
		&cli.StringSliceFlag{
			Name:        "collector-frees-off",
			Usage:       "stop freeing on the named volume, recorded in the state root so later starts keep it off",
			Destination: &f.off,
		},
		&cli.BoolFlag{
			Name: "trust-listed-refs",
			Usage: "copy blocks with the child lists their source recorded as if read from content, the old behavior; " +
				"refused while any volume frees, since such a list may lack a child a free would then take. " +
				"Verify the copied lists with debug ref-repair before turning frees on",
			Destination: &f.trustListed,
		},
		&cli.BoolFlag{
			Name: "collector-keep-unreferenced",
			Usage: "keep on the front of each --collector-frees volume the entries of absent blocks nothing references, the old behavior; " +
				"such an entry holds the flip, so the volume frees nothing until the block is recorded as a hole or refilled. " +
				"Recorded with the volume; name it again without this flag to clear it",
			Destination: &f.keepUnreferenced,
		},
		&cli.BoolFlag{
			Name: recountOnRewriteFlag,
			Usage: "recount each --collector-frees volume when a list gains a child or a released block regains a holder, the old behavior, " +
				"instead of logging the children's holders; the recount holds every free until it finishes. " +
				"Recorded with the volume; name it again without this flag to clear it",
			Destination: &f.recountOnRewrite,
		},
		&cli.BoolFlag{
			Name: "collector-peer-held-pending",
			Usage: "land on the front of each --collector-frees volume the absent blocks a writer declares held by peers, " +
				"such as the payloads other devices wrote that a space replays, the old behavior; " +
				"such a block holds the flip until a put stores it. " +
				"It governs later puts only; --collector-frees-off stops every free. " +
				"Recorded with the volume; name it again without this flag to clear it",
			Destination: &f.peerHeldPending,
		},
		&cli.BoolFlag{
			Name: "collector-verify-online",
			Usage: "prove the collector's settle front from each block's stored bytes under the account's Space keys, " +
				"so lists a copy wrote unverified stop holding the flip without a ref repair; off leaves the front to a walk. " +
				"Recorded in the state root so later starts keep it; --collector-verify-online-off turns it off",
			Destination: &f.verifyOnline,
		},
		&cli.BoolFlag{
			Name:        "collector-verify-online-off",
			Usage:       "stop proving the collector's settle front online, recorded in the state root so later starts keep it off",
			Destination: &f.verifyOnlineOff,
		},
	}
}

// Load applies this start's flags to the intent under root, the serve's
// state root, writes the result when it changed, and keeps it for
// ConfigureVolume. It sets the process's online front proof from the result,
// so a start without the flag proves as the last one that named it did. It
// refuses, before writing anything, a name in both --collector-frees and
// --collector-frees-off, both online proof flags, a rollback flag without
// --collector-frees, a --collector-frees name with no Volume file under root,
// since a mistyped name would leave frees off while the operator believes
// collection runs, a --collector-frees-off name that is neither in the intent
// nor a Volume file, since it would leave the meant Volume freeing, and
// --trust-listed-refs while any Volume frees. A file
// that does not parse refuses the start rather than reading as frees off.
func (f *CollectorFrees) Load(root string) error {
	// Read the stored intent.
	stored, err := cli_frees.ReadFile(root)
	if err != nil {
		return err
	}

	// Refuse contradictory flags and names that are not Volume files. An off
	// name the intent lacks must still name a Volume file, so a mistyped off
	// cannot leave the Volume the operator meant freeing.
	on, off := f.volumes.Value(), f.off.Value()
	if f.verifyOnline && f.verifyOnlineOff {
		return errors.New("collector-verify-online: also turned off by --collector-verify-online-off")
	}
	if len(on) == 0 && (f.keepUnreferenced || f.recountOnRewrite || f.peerHeldPending) {
		return errors.New("collector rollback flags apply to the volumes named by --collector-frees; name them")
	}
	named := make(map[string]struct{}, len(on))
	for _, name := range on {
		named[name] = struct{}{}
	}
	for _, name := range off {
		if err := cli_frees.ValidateName(name); err != nil {
			return err
		}
		if _, ok := named[name]; ok {
			return errors.Errorf("collector-frees %q: also named by --collector-frees-off", name)
		}
		if stored.Find(name) != nil {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, name+storage_native.VolumeExt)); err != nil {
			return errors.Wrapf(err, "collector-frees-off %q", name)
		}
	}
	for _, name := range on {
		if err := cli_frees.ValidateName(name); err != nil {
			return err
		}
		if _, err := os.Stat(filepath.Join(root, name+storage_native.VolumeExt)); err != nil {
			return errors.Wrapf(err, "collector-frees %q", name)
		}
	}

	// Apply the flags to the stored intent.
	intent := stored.CloneVT()
	for _, name := range on {
		intent.Put(&cli_frees.Volume{
			Name:             name,
			KeepUnreferenced: f.keepUnreferenced,
			RecountOnRewrite: f.recountOnRewrite,
			PeerHeldPending:  f.peerHeldPending,
		})
	}
	for _, name := range off {
		intent.Remove(name)
	}
	if f.verifyOnline || f.verifyOnlineOff {
		intent.VerifyOnline = f.verifyOnline
	}

	// Refuse trusting listed refs while any Volume frees.
	if f.trustListed && len(intent.GetVolume()) != 0 {
		return errors.New("trust-listed-refs: refused while a volume frees, since a copied list may lack a child a free would take; " +
			"turn its frees off with --collector-frees-off first")
	}

	// Record a changed intent before any Volume opens under it.
	if !intent.EqualVT(stored) {
		if err := cli_frees.WriteFile(root, intent); err != nil {
			return err
		}
	}
	f.root, f.intent = filepath.Clean(root), intent

	// Set the front proof the sweeps read, before any Volume opens.
	refscan.SetFrontProve(intent.GetVerifyOnline())
	return nil
}

// Check logs the Volumes that free and sets --trust-listed-refs for the
// process. busRoot is the state root the bus opens its Volumes in. Check
// refuses a bus root other than the one Load read, since the intent, and any
// off this start wrote to it, would then miss the Volumes the bus opens.
func (f *CollectorFrees) Check(le *logrus.Entry, busRoot string) error {
	// Set trusting listed refs, which Load refused while any Volume frees.
	if f.trustListed {
		block.SetTrustListedRefs(true)
		le.Warn("trusting listed refs as read from content; verify copied lists with debug ref-repair before turning frees on")
	}

	// Refuse a bus in another root even when the intent is empty, since an
	// off this start recorded would then miss the Volumes the bus opens.
	if filepath.Clean(busRoot) != f.root {
		return errors.Errorf("collector-frees: the bus opens volumes in %q, not %q where the intent is", busRoot, f.root)
	}

	// Log the intent. A Volume that frees without the online proof frees
	// nothing while a list a copy wrote unverified sits on its front.
	le = le.WithField("verify-online", f.intent.GetVerifyOnline())
	vols := f.intent.GetVolume()
	if len(vols) == 0 {
		le.Info("collector frees off on every volume")
		return nil
	}
	names := make([]string, len(vols))
	for i, vol := range vols {
		names[i] = vol.GetName()
		if _, err := os.Stat(filepath.Join(f.root, names[i]+storage_native.VolumeExt)); err != nil {
			le.WithError(err).WithField("volume", names[i]).Warn("collector frees named a volume with no file")
		}
	}
	le.WithField("volumes", names).Info("collector frees named")
	return nil
}

// SetPreserveOnImport keeps persisted collector-frees switches intact and
// disables periodic collection when an offline import command builds its bus.
func (f *CollectorFrees) SetPreserveOnImport() {
	f.preserveOnImport = true
}

// ConfigureVolume turns frees on, under the hold-until-free rule they run
// under, for an s4db Volume the intent names in its state root.
func (f *CollectorFrees) ConfigureVolume(id string, conf config.Config) {
	// Find a named s4db Volume by its directory and file name.
	volumeConf, ok := conf.(*volume_s4db.Config)
	if !ok {
		return
	}

	// Import writes must honor existing root holds. Leave the persisted
	// switch alone and disable periodic collection in this short-lived bus.
	if f.intent == nil {
		if f.preserveOnImport {
			store := volumeConf.GetStoreConfig().CloneVT()
			if store == nil {
				store = &store_kvtx.Config{}
			}
			store.CollectorFrees = false
			store.PreserveCollectorFrees = true
			volumeConf.StoreConfig = store
			ctrl := volumeConf.GetVolumeConfig().CloneVT()
			if ctrl == nil {
				ctrl = &volume_controller.Config{}
			}
			ctrl.GcIntervalDur = "0s"
			volumeConf.VolumeConfig = ctrl
		}
		return
	}
	path := filepath.Clean(volumeConf.GetPath())
	if filepath.Dir(path) != f.root {
		return
	}
	vol := f.intent.Find(strings.TrimSuffix(filepath.Base(path), storage_native.VolumeExt))
	if vol == nil {
		return
	}

	// Turn frees on in its store config, keeping the rest.
	storeConf := volumeConf.GetStoreConfig().CloneVT()
	if storeConf == nil {
		storeConf = &store_kvtx.Config{}
	}
	storeConf.CollectorFrees = true
	storeConf.CollectorKeepUnreferenced = vol.GetKeepUnreferenced()
	storeConf.CollectorRecountOnRewrite = vol.GetRecountOnRewrite()
	storeConf.CollectorPeerHeldPending = vol.GetPeerHeldPending()
	volumeConf.StoreConfig = storeConf
}
