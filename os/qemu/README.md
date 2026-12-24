# Spacewave OS QEMU harness

`os/qemu` provides the QEMU launcher and automated acceptance trials for
Spacewave OS:

- `runner.go` / `os/cmd/spacewave-qemu` / `run-console.sh` — routes Spacewave OS
  QEMU launches through the unified `forge/sandbox/kvmqemu` `SandboxRuntime`
  adapter (QMP lifecycle, pidfile, crash-log capture, and zero-SSH GuestBridge).
- `run_app.py` — container-internal serial marker harness consumed by
  `rehearse.sh` and Flowgraph rehearsal steps.
- `rehearse.sh` — builds a 4 GiB test disk from a built image, boots it on
  QEMU user networking, verifies growth/pinning/authorization/data creation,
  and runs the three trials below before writing a root-matched receipt.
- `kill_trial.py` — writes 32 synced 256 KiB records across two abrupt
  `SIGKILL` cuts mid-write and verifies every acknowledged record survives
  (`KILL_TRIAL_PASS`).
- `revision_trial.py` — exercises seven boots (including two `SIGKILL` cuts)
  staging a good revision, accepting it, booting a broken revision on trial,
  and rolling back to the good revision with `/data` intact
  (`REVISION_TRIAL_PASS`).
- `refusal_trial.py` — boots a disk signed by an unpinned key against an
  existing pinned signer and verifies `spacewave-init` refuses before serving
  the root (`REFUSAL_TRIAL_PASS`).
- `install.sh` — writes a deployable QEMU disk image (`disk.img`) beside its
  boot set without a pre-created data Volume.
- `package_daemon.py` — packages a static `spacewave` binary, CA bundle, and
  mountpoints into the image assets tar. `--guestbridge` and `--git` add static
  `spacewave-guestbridge` and `spacewave-git` binaries, the second as
  `/usr/bin/git`.
- `install-tools.sh` — installs an unprivileged Debian amd64 tool bundle
  (QEMU, `btrfs-progs`, GNU `cpio`, static BusyBox) for hosts without system
  packages.

## Running the interactive console

```sh
ACCEL=kvm sh os/qemu/run-console.sh /path/to/bzImage /path/to/rootfs.cpio.lz4 /path/to/disk.img
```

Set `ACCEL=tcg` when `/dev/kvm` is unavailable. Use `poweroff` inside the guest
for a clean shutdown.
