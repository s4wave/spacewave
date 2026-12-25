# Spacewave OS

Spacewave OS is a minimal, immutable-root Linux distribution built and managed
through Spacewave Spaces, Forge Flowgraphs, and content-addressed UnixFS
storage.

See [DESIGN.md](DESIGN.md) for the full architecture, security model, revision
state machine, `s4fs` kernel filesystem design, and TLA+ specifications.

## Package layout

| Path | Responsibility |
| --- | --- |
| `os/boot/` | `spacewave-init` runtime, revision switching, boot-set adapters, direct `/data` mount, status screen, and TLA+ boot specs (`PersistentBoot`, `DataVolume`, `GuestConsole`, `OSEnroll`, `OSRevision`) |
| `os/cmd/spacewave-init/` | Static Linux PID 1 initramfs binary |
| `os/container/` | Linux namespace container runner (`s4fs` over native UnixFS trees or direct OCI HTTP `Range` cursors, no Docker daemon required) |
| `os/devimage/` | Development image for Sandboxes: its lock, build Step and publishing Flowgraph; see [os/devimage/README.md](devimage/README.md) |
| `os/flash/` | Install card writer (signed image, `signers`, reusable bootstrap `grant`, optional Wi-Fi pre-fill; never writes a Device key) |
| `os/image/` | Image authorization (`os/image/sign`, `os/image/build`, `os/image/name`) and reference package-tree merge/diff (`os/image/merge`) |
| `os/release/` | `os/release` World object and publish controller |
| `os/skiff/` | SkiffOS config package (`spacewave/os`), `s4fs` Linux kernel module (`s4fs-kmod/`), and `skiff-core` config importer (`os/skiff/import`) |
| `os/system/` | `os/system` fleet controller, reboot policies (`AUTO_LATEST`, `MANUAL`, `MAINTENANCE_WINDOW`, `PINNED`), and `stager` RPC |
| `os/workspace/` | `SkiffOSWorkspace` / `SkiffOSLayer` proto contract edited by the Spacewave OS Editor (`app/os/`) |
| `os/qemu/` | QEMU console launcher, rehearsal pipeline, kill trial, revision trial, and refusal trial |
| `os/storage/` | Native ext4 vs. Btrfs loopback storage benchmark helper |
| `os/ovh/` | Disposable cloud VM helper for nested KVM tests |

## Quick commands

Build `spacewave-init` for Linux:

```sh
CGO_ENABLED=0 GOOS=linux go build -o spacewave-init ./os/cmd/spacewave-init
```

Run the OS unit tests and TLA+ model checks:

```sh
go test ./os/... ./db/unixfs/s4fs ./db/unixfs/oci
```

Run the interactive QEMU console (requires a kernel, initramfs, and seeded disk):

```sh
ACCEL=kvm sh os/qemu/run-console.sh /path/to/bzImage /path/to/rootfs.cpio.lz4 /path/to/disk.img
```

Press `Ctrl-a x` to exit QEMU, or run `poweroff` inside the guest for a clean
shutdown. See [os/qemu/README.md](qemu/README.md) for the rehearsal, kill,
revision, and refusal trials.
