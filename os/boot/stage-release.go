package boot

import (
	"context"
	"errors"
	"net"
	"path/filepath"

	"github.com/aperturerobotics/starpc/srpc"
	block_rpc "github.com/s4wave/spacewave/db/block/rpc"
	block_rpc_client "github.com/s4wave/spacewave/db/block/rpc/client"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	os_image "github.com/s4wave/spacewave/os/image"
	os_system_stager "github.com/s4wave/spacewave/os/system/stager"
	"github.com/sirupsen/logrus"
)

// daemonSocket selects the daemon's socket in its state directory, as
// core/daemon's SocketName does.
const daemonSocket = "spacewave.sock"

// StageReleaseArgs returns the init arguments of the child that stages the
// next release the Device's os/system node serves into the image store in
// system, verified against the signers system and data pin. The console runs
// it as a child because its own process holds the store's read-only handle.
func StageReleaseArgs(system, data string) []string {
	return []string{"stage-release", system, data}
}

// StageReleaseArgsWithBootSet returns stage-release arguments that also invoke
// the board boot-set adapter rooted at bootSetDir whenever /boot-set changes
// between the accepted and trial revisions.
func StageReleaseArgsWithBootSet(system, data, bootSetDir string) []string {
	return []string{"stage-release", system, data, bootSetDir}
}

// RunStageRelease stages one release from the os/system node served by the
// daemon whose state lives under data, with arguments from StageReleaseArgs.
// RunStageRelease reports the image store's revisions to the node, which serves
// the revisions to the Device's update state, then watches the node's release
// and stages the first one a pinned signer authorized that is neither the
// accepted revision nor the trial that last rolled back, reporting the staging
// and then the trial. It returns nil once the trial is staged, so the console
// reboots into it. It returns an error when the daemon or the node stops
// serving, or when a trial is already pending, and the console runs it again
// after a backoff. Running the child again reports the revisions again.
func RunStageRelease(args []string) error {
	// Select the store, the daemon's state, optional boot-set dir and the log.
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	system, data := args[0], args[1]
	bootSetDir := ""
	if len(args) >= 3 {
		bootSetDir = args[2]
	}

	// Read the revisions a new release must differ from.
	pinned, err := PinSigners(system, data)
	if err != nil {
		return err
	}
	revs, err := readRevisions(ctx, system, pinned)
	if err != nil {
		return err
	}

	// Connect to the node through the daemon's socket.
	conn, err := net.Dial("unix", filepath.Join(data, "daemon", daemonSocket))
	if err != nil {
		return err
	}
	defer conn.Close()
	client, err := srpc.NewClientWithConn(conn, true, nil)
	if err != nil {
		return err
	}
	stager := os_system_stager.NewSRPCStagerClient(client)

	// Report the revisions, and stage nothing while a trial is pending.
	report := revs.report()
	if _, err := stager.ReportRevision(ctx, report); err != nil {
		return err
	}
	if revs.trial.auth != nil {
		return errors.New("stage: a trial is pending")
	}
	strm, err := stager.WatchRelease(ctx, &os_system_stager.WatchReleaseRequest{})
	if err != nil {
		return err
	}
	blocks := block_rpc.NewSRPCBlockStoreClientWithServiceID(client, os_system_stager.BlocksServiceID)

	// Stage the first new release a pinned signer authorized.
	for {
		resp, err := strm.Recv()
		if err != nil {
			return errors.Join(errors.New("watch release"), err)
		}
		signed := resp.GetRelease().GetAuthorization()
		image, _, err := os_image.VerifyImage(signed, pinned)
		if err != nil {
			println("SPACEWAVE_OS_RELEASE_REFUSED " + err.Error())
			continue
		}
		root := image.GetRootRef()
		if skip, err := revs.skipRelease(image); err != nil {
			return err
		} else if skip != "" {
			println("SPACEWAVE_OS_RELEASE_SKIPPED root=" + root.MarshalString() + " reason=" + skip)
			continue
		}
		report.Update = &os_system_stager.Revision_Staging{Staging: root}
		if _, err := stager.ReportRevision(ctx, report); err != nil {
			return err
		}
		src := block_rpc_client.NewBlockStore(blocks, root.GetHash().GetHashType(), true)
		copied, err := StageRevision(ctx, le, system, src, signed, image)
		if err != nil {
			return err
		}
		le.Infof("staged release %s; copied %d blocks", root.MarshalString(), copied)

		// Stage the board's boot set when a boot-set directory is configured
		// and /boot-set inside the trial image changed from accepted.
		if bootSetDir != "" {
			if stagedBoot, err := stageBootSetFromStore(ctx, le, system, bootSetDir, revs.accepted.image, image); err != nil {
				return err
			} else if stagedBoot {
				le.Infof("staged changed boot-set into %s", bootSetDir)
			}
		}

		// Under a manual or maintenance-window policy, report Ready to reboot
		// and wait until the node signals a reboot trigger.
		if resp.GetHoldReboot() && !resp.GetRebootRequested() {
			report.Update = &os_system_stager.Revision_ReadyToReboot{ReadyToReboot: root}
			if _, err := stager.ReportRevision(ctx, report); err != nil {
				return err
			}
			for {
				next, err := strm.Recv()
				if err != nil {
					return errors.Join(errors.New("wait reboot trigger"), err)
				}
				if !next.GetHoldReboot() || next.GetRebootRequested() {
					break
				}
			}
		}

		// The trial is published, so the console must reboot into it
		// even when this report fails. The trial's boot reports again.
		report.Update = &os_system_stager.Revision_Trial{Trial: root}
		if _, err := stager.ReportRevision(ctx, report); err != nil {
			le.WithError(err).Warn("cannot report the staged trial")
		}
		return nil
	}
}

// skipRelease returns why image needs no staging, or "" when it does: it is
// the accepted revision, or the trial that last rolled back, which would roll
// back again.
func (r *revisions) skipRelease(image *bucket.ObjectRef) (string, error) {
	// Skip the running revision.
	root := image.GetRootRef()
	if root.EqualsRef(r.accepted.image.GetRootRef()) {
		return "accepted", nil
	}

	// Skip the trial that last rolled back.
	record, err := rolledBackRecord(root)
	if err != nil {
		return "", err
	}
	if record.Ref.EqualsRef(r.rolledBack) {
		return "rolled-back", nil
	}
	return "", nil
}

// stageBootSetFromStore opens read-only UnixFS views of accepted and trial
// inside system's image store and invokes DirectoryBootSetAdapter when
// /boot-set changed.
func stageBootSetFromStore(
	ctx context.Context,
	le *logrus.Entry,
	system, bootSetDir string,
	accepted, trial *bucket.ObjectRef,
) (bool, error) {
	// Open the image store read-only to inspect both revision trees.
	vol, err := volume_s4db.NewVolume(ctx, le, &volume_s4db.Config{
		Path:          filepath.Join(system, "image.s4wave"),
		NoGenerateKey: true,
		ReadOnly:      true,
	})
	if err != nil {
		return false, err
	}
	defer vol.Close() //nolint:errcheck

	// Open UnixFS handles for the accepted and trial image roots.
	openHandle := func(ref *bucket.ObjectRef) (*unixfs.FSHandle, error) {
		// Return nil for an absent image ref, else open a read-only handle.
		if ref == nil || ref.GetRootRef() == nil {
			return nil, nil
		}
		cs, err := imageCursor(ctx, le, vol, ref)
		if err != nil {
			return nil, err
		}
		fs := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, cs, nil)
		h, err := unixfs.NewFSHandle(fs)
		if err != nil {
			fs.Release()
			return nil, err
		}
		return h, nil
	}
	accHandle, err := openHandle(accepted)
	if err != nil {
		return false, err
	}
	if accHandle != nil {
		defer accHandle.Release()
	}
	trialHandle, err := openHandle(trial)
	if err != nil {
		return false, err
	}
	if trialHandle != nil {
		defer trialHandle.Release()
	}

	// Stage the changed boot set through the detected board adapter.
	adapter, err := selectBootSetAdapter(bootSetDir)
	if err != nil {
		return false, err
	}
	return StageBootSetIfChanged(ctx, accHandle, trialHandle, adapter)
}

// selectBootSetAdapter chooses Pi4BootSetAdapter when bootSetDir holds a
// Raspberry Pi 4 FAT32 boot partition and DirectoryBootSetAdapter otherwise.
func selectBootSetAdapter(bootSetDir string) (BootSetAdapter, error) {
	if IsPi4BootPartition(bootSetDir) {
		return NewPi4BootSetAdapter(bootSetDir)
	}
	return NewDirectoryBootSetAdapter(bootSetDir)
}
