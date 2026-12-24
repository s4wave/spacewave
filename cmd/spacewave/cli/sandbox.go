//go:build !js

package spacewave_cli

import (
	"context"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	cli_entrypoint "github.com/s4wave/spacewave/bldr/cli/entrypoint"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_s4fsns "github.com/s4wave/spacewave/forge/sandbox/s4fsns"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

// newSandboxCommand builds the spacewave sandbox command group for creating
// and controlling unified spacewave/sandbox World objects.
func newSandboxCommand(_ func() cli_entrypoint.CliBus) *cli.Command {
	// Declare shared Space and client flags for all sandbox subcommands.
	var statePath string
	var sessionIdx uint
	var spaceID string
	flags := append(clientFlags(&statePath, &sessionIdx), vmSpaceFlag(&spaceID))
	return &cli.Command{
		Name:    "sandbox",
		Aliases: []string{"sandboxes"},
		Usage:   "manage unified sandboxes and KVM virtual machines",
		Flags:   flags,
		Subcommands: []*cli.Command{
			newSandboxListCommand(&statePath, &sessionIdx, &spaceID),
			newSandboxCreateCommand(&statePath, &sessionIdx, &spaceID),
			newSandboxFillCacheCommand(&statePath, &sessionIdx, &spaceID),
			newSandboxStateCommand(
				"boot",
				"request a sandbox boot",
				s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING,
				&statePath, &sessionIdx, &spaceID,
			),
			newSandboxStateCommand(
				"stop",
				"request a sandbox stop",
				s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_DORMANT,
				&statePath, &sessionIdx, &spaceID,
			),
			newSandboxStateCommand(
				"snapshot",
				"capture a sandbox checkpoint",
				s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_SNAPSHOTTING,
				&statePath, &sessionIdx, &spaceID,
			),
			newSandboxStateCommand(
				"restore",
				"restore a sandbox from its checkpoint",
				s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RESTORING,
				&statePath, &sessionIdx, &spaceID,
			),
		},
	}
}

// newSandboxListCommand lists every spacewave/sandbox object in the Space.
func newSandboxListCommand(statePath *string, sessionIdx *uint, spaceID *string) *cli.Command {
	return &cli.Command{
		Name:  "list",
		Usage: "list spacewave/sandbox objects in the Space",
		Action: func(c *cli.Context) error {
			return withVmSpace(c, *statePath, sessionIndex32(*sessionIdx), *spaceID, func(
				_ *sdkClient,
				_ s4wave_space.SRPCSpaceResourceServiceClient,
				engine world.Engine,
			) error {
				// Snapshot all spacewave/sandbox objects from the World.
				tx, err := engine.NewTransaction(c.Context, false)
				if err != nil {
					return err
				}
				sandboxes, keys, err := world_types.ListCollectObjectsWithType[s4wave_sandbox.Sandbox](c.Context, tx, s4wave_sandbox.SandboxTypeID)
				tx.Discard()
				if err != nil {
					return err
				}
				for i, sb := range sandboxes {
					if sb == nil || i >= len(keys) {
						continue
					}
					_, _ = os.Stdout.WriteString(
						keys[i] + "\t" + sb.GetName() + "\t" +
							sb.GetBackendId() + "\t" +
							sb.GetObservedState().String() + "\t" +
							sb.GetDisplayObjectKey() + "\t" +
							sb.GetErrorMessage() + "\n",
					)
				}
				return nil
			})
		},
	}
}

// newSandboxCreateCommand creates a new spacewave/sandbox World object.
func newSandboxCreateCommand(statePath *string, sessionIdx *uint, spaceID *string) *cli.Command {
	var (
		name       string
		backend    string
		kernelPath string
		initramfs  string
		diskPath   string
		accel      string
		milliCPU   uint64
		memoryMB   uint64
		guiWayland bool
		bootNow    bool
		rootKey    string
		entrypoint string
		dev        sandboxDevArgs
	)
	return &cli.Command{
		Name:      "create",
		Usage:     "create a spacewave/sandbox World object",
		ArgsUsage: "[<object-key>]",
		Flags: append([]cli.Flag{
			&cli.StringFlag{Name: "name", Usage: "display name", Value: "Spacewave OS KVM", Destination: &name},
			&cli.StringFlag{Name: "backend", Usage: "backend (kvm-qemu, s4fs-ns, bwrap)", Value: forge_sandbox.BackendKvmQemu, Destination: &backend},
			&cli.StringFlag{Name: "kernel", Usage: "path to Linux bzImage kernel", Destination: &kernelPath},
			&cli.StringFlag{Name: "initramfs", Usage: "path to Spacewave OS initramfs archive", Destination: &initramfs},
			&cli.StringFlag{Name: "disk", Usage: "path to Spacewave OS virtio disk image", Destination: &diskPath},
			&cli.StringFlag{Name: "accel", Usage: "QEMU accelerator (kvm or tcg)", Value: "kvm", Destination: &accel},
			&cli.Uint64Flag{Name: "milli-cpu", Usage: "CPU allocation in milli-cores", Value: 2000, Destination: &milliCPU},
			&cli.Uint64Flag{Name: "memory-mb", Usage: "memory allocation in MiB", Value: 1024, Destination: &memoryMB},
			&cli.BoolFlag{Name: "gui", Usage: "enable headless Wayland virtual display", Value: true, Destination: &guiWayland},
			&cli.BoolFlag{Name: "boot", Usage: "immediately set desired_state=BOOTING after creation", Destination: &bootNow},
			&cli.StringFlag{Name: "root", Usage: "Space UnixFS object key to use as the root filesystem (s4fs-ns)", Destination: &rootKey},
			&cli.StringFlag{
				Name:        "entrypoint",
				Usage:       "workload command, split on spaces (s4fs-ns default serves GuestBridge for Terminal)",
				Destination: &entrypoint,
			},
			&cli.StringSliceFlag{
				Name: "mount",
				Usage: "mount as KIND:SOURCE:TARGET[:ro] with KIND unixfs (Space object key), " +
					"git (git/worktree object key), " +
					"host (host path that SPACEWAVE_SANDBOX_HOST_PATHS allows on the Worker's Device, " +
					"and SPACEWAVE_FORGE_READ_PATHS or SPACEWAVE_FORGE_WRITE_PATHS lists), " +
					"or tmpfs (empty source); repeatable",
			},
		}, dev.BuildFlags()...),
		Action: func(c *cli.Context) error {
			// Build the SandboxSpec for the requested backend.
			objKey := strings.TrimSpace(c.Args().First())
			if objKey == "" {
				objKey = "sandbox/" + strings.ToLower(ulid.NewULID())
			}
			spec, err := buildSandboxSpecFromFlags(backend, kernelPath, initramfs, diskPath, accel, milliCPU, memoryMB, guiWayland)
			if err != nil {
				return err
			}
			if err := applySandboxWorkloadFlags(spec, rootKey, entrypoint, c.StringSlice("mount")); err != nil {
				return err
			}
			if err := dev.apply(spec, c.StringSlice("ignore")); err != nil {
				return err
			}

			// Commit CreateSandboxOp (and optional SetSandboxStateOp BOOTING).
			return withVmSpace(c, *statePath, sessionIndex32(*sessionIdx), *spaceID, func(
				_ *sdkClient,
				_ s4wave_space.SRPCSpaceResourceServiceClient,
				engine world.Engine,
			) error {
				// Apply CreateSandboxOp and optional immediate BOOTING state op.
				now := time.Now().UTC()
				createOp := s4wave_sandbox.NewCreateSandboxOp(objKey, name, spec, "", now)
				err := world.ExecTransaction(c.Context, engine, true, func(ctx context.Context, tx world.WorldState) error {
					if _, _, err := tx.ApplyWorldOp(ctx, createOp, ""); err != nil {
						return err
					}
					if bootNow {
						bootOp := s4wave_sandbox.NewSetSandboxStateOp(objKey, s4wave_sandbox.SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_BOOTING, "", false, now)
						if _, _, err := tx.ApplyWorldOp(ctx, bootOp, ""); err != nil {
							return err
						}
					}
					return nil
				})
				if err != nil {
					return errors.Wrap(err, "create sandbox")
				}
				_, _ = os.Stdout.WriteString(objKey + "\n")
				return nil
			})
		},
	}
}

// newSandboxStateCommand builds a lifecycle state transition subcommand.
func newSandboxStateCommand(
	cmdName, usage string,
	desired s4wave_sandbox.SandboxLifecycleState,
	statePath *string,
	sessionIdx *uint,
	spaceID *string,
) *cli.Command {
	var checkpointKey string
	var diskOnlyColdBoot bool
	return &cli.Command{
		Name:      cmdName,
		Usage:     usage,
		ArgsUsage: "<sandbox-key>",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "checkpoint", Usage: "checkpoint object key for restore", Destination: &checkpointKey},
			&cli.BoolFlag{Name: "disk-only", Usage: "cold-boot from checkpoint disk overlay after ABI mismatch", Destination: &diskOnlyColdBoot},
		},
		Action: func(c *cli.Context) error {
			// Require the target sandbox object key and commit SetSandboxStateOp.
			objKey := strings.TrimSpace(c.Args().First())
			if objKey == "" {
				return errors.New("sandbox object key required")
			}
			return withVmSpace(c, *statePath, sessionIndex32(*sessionIdx), *spaceID, func(
				_ *sdkClient,
				_ s4wave_space.SRPCSpaceResourceServiceClient,
				engine world.Engine,
			) error {
				// Commit SetSandboxStateOp to the Space World.
				op := s4wave_sandbox.NewSetSandboxStateOp(objKey, desired, checkpointKey, diskOnlyColdBoot, time.Now().UTC())
				err := world.ExecTransaction(c.Context, engine, true, func(ctx context.Context, tx world.WorldState) error {
					_, _, err := tx.ApplyWorldOp(ctx, op, "")
					return err
				})
				if err != nil {
					return errors.Wrap(err, "set sandbox state")
				}
				_, _ = os.Stdout.WriteString(desired.String() + "\n")
				return nil
			})
		},
	}
}

// buildSandboxSpecFromFlags builds a validated SandboxSpec from CLI flags.
func buildSandboxSpecFromFlags(
	backend, kernelPath, initramfs, diskPath, accel string,
	milliCPU, memoryMB uint64,
	guiWayland bool,
) (*forge_sandbox.SandboxSpec, error) {
	// Populate isolation floor and typed backend config from the selected backend.
	spec := &forge_sandbox.SandboxSpec{
		NetworkMode: forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		Entrypoint:  []string{"/init"},
		MilliCpu:    milliCPU,
		MemoryBytes: memoryMB << 20,
		Capabilities: &forge_sandbox.HardwareCapabilities{
			GuiWayland: guiWayland,
		},
	}
	switch strings.TrimSpace(backend) {
	case "", forge_sandbox.BackendKvmQemu:
		spec.IsolationFloor = forge_sandbox.IsolationFloor_ISOLATION_FLOOR_NATIVE_KVM
		spec.Backend = &forge_sandbox.SandboxSpec_KvmQemu{
			KvmQemu: &forge_sandbox.KvmQemuBackendConfig{
				KernelPath:    kernelPath,
				InitramfsPath: initramfs,
				DiskPath:      diskPath,
				Accel:         accel,
			},
		}
	case forge_sandbox.BackendS4fsNs:
		spec.IsolationFloor = forge_sandbox.IsolationFloor_ISOLATION_FLOOR_LINUX_NAMESPACE
		spec.Backend = &forge_sandbox.SandboxSpec_S4FsNs{
			S4FsNs: &forge_sandbox.S4FsNsBackendConfig{},
		}
	case forge_sandbox.BackendBwrap:
		spec.IsolationFloor = forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP
		spec.Backend = &forge_sandbox.SandboxSpec_Bwrap{
			Bwrap: &forge_sandbox.BwrapBackendConfig{},
		}
	default:
		return nil, errors.Errorf("unsupported sandbox backend %q", backend)
	}
	return spec, spec.Validate()
}

// s4fsNsDefaultEntrypoint serves GuestBridge on the socket the s4fs-ns runtime
// binds, so the sandbox viewer's Terminal can attach. The root must ship
// spacewave-guestbridge and /bin/sh.
var s4fsNsDefaultEntrypoint = []string{
	"/usr/bin/spacewave-guestbridge",
	"--unix-socket", sandbox_s4fsns.GuestBridgeRunDir + "/" + sandbox_s4fsns.GuestBridgeSocketName,
}

// applySandboxWorkloadFlags sets the root, entrypoint, and mounts from the
// create flags and validates the result.
func applySandboxWorkloadFlags(spec *forge_sandbox.SandboxSpec, rootKey, entrypoint string, mounts []string) error {
	// Set the Space UnixFS root.
	if key := strings.TrimSpace(rootKey); key != "" {
		spec.Root = &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_Unixfs{Unixfs: &forge_sandbox.UnixfsRoot{ObjectKey: key}},
		}
	}

	// Pick the entrypoint: the flag, else the s4fs-ns GuestBridge default.
	switch {
	case strings.TrimSpace(entrypoint) != "":
		spec.Entrypoint = strings.Fields(entrypoint)
	case spec.GetS4FsNs() != nil:
		spec.Entrypoint = slices.Clone(s4fsNsDefaultEntrypoint)
	}

	// Parse each mount.
	for _, raw := range mounts {
		m, err := parseSandboxMount(raw)
		if err != nil {
			return err
		}
		spec.Mounts = append(spec.Mounts, m)
	}
	return spec.Validate()
}

// parseSandboxMount parses KIND:SOURCE:TARGET[:ro].
func parseSandboxMount(raw string) (*forge_sandbox.Mount, error) {
	// Split the fields and read the optional ro flag.
	parts := strings.Split(raw, ":")
	if len(parts) < 3 || len(parts) > 4 {
		return nil, errors.Errorf("mount %q: want KIND:SOURCE:TARGET[:ro]", raw)
	}
	m := &forge_sandbox.Mount{Source: parts[1], Target: parts[2]}
	if len(parts) == 4 {
		if parts[3] != "ro" {
			return nil, errors.Errorf("mount %q: unknown option %q, want ro", raw, parts[3])
		}
		m.ReadOnly = true
	}
	switch parts[0] {
	case "unixfs":
		m.Kind = forge_sandbox.MountKind_MOUNT_KIND_UNIXFS
	case "git":
		m.Kind = forge_sandbox.MountKind_MOUNT_KIND_GIT_DIR
	case "host":
		m.Kind = forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND
	case "tmpfs":
		m.Kind = forge_sandbox.MountKind_MOUNT_KIND_TMPFS
	default:
		return nil, errors.Errorf("mount %q: unknown kind %q, want unixfs, git, host, or tmpfs", raw, parts[0])
	}
	return m, nil
}
