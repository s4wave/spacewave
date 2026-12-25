# Spacewave OS Design

Spacewave OS boots Linux machines from signed, content-addressed UnixFS trees
and manages builds, releases, and fleet updates through Spacewave Flowgraphs.

## Core principles

1. **Flowgraphs are the source of truth.** OS Configs (`os/workspace`), build
   pipelines (`forge/lib/skiffos`, `os/image/build`, `os/image/sign`,
   `os/release/publish`), and fleet assignments (`os/system`) all live in the
   Space World. The UI views in `app/os/` read and write those objects directly.
2. **Signed roots, per-device identity.** A Space owner signs an image World
   root (`os/image`) via `peer.SignWithPeer`. First boot pins the card's signer
   set into `/data` and verifies every revision against the pinned set before
   serving `/`. Install cards carry a reusable bootstrap grant and optional
   Wi-Fi credentials, never a Device identity key; each machine generates its
   own key on first boot and enrolls once the Space is reachable.
3. **Atomic revisions with automatic rollback.** Each revision is stored under
   content-addressed named roots (`accepted`, `trial`, `attempted`,
   `rolled-back`) updated via compare-and-swap (`SetBucketRoots`). A failed or
   power-cut trial rolls back to `accepted` on the next boot without touching
   `/data`.
4. **High-performance read/write `s4fs` kernel filesystem.** `s4fs`
   (`db/unixfs/s4fs` + `os/skiff/spacewave/os/s4fs-kmod`) serves any
   `unixfs.FSCursor` directly into the Linux page cache over a concurrent
   multi-queue `/dev/s4fs` channel (separate from `db/unixfs/v86fs`). Frozen
   system roots mount read-only (`-o ro`); writable `/data` volumes and
   containers mount read/write with buffered write-back and explicit `fsync`
   durability barriers.
5. **No Docker daemon required.** Containers (`os/container`) run in Linux
   namespaces over `s4fs`, mounting either native Space UnixFS trees or direct
   OCI/Docker registries on demand via HTTP `Range` requests (`db/unixfs/oci`).
6. **Flexible `/data` storage.** `/data` supports both a Space/UnixFS Volume
   and a direct local ext4/xfs mount (`os/boot/direct-data-mount.go`), keeping
   crash-durable atomic writes on both.

## Build, release, and update flow

1. **Compose:** Users edit a `SkiffOSWorkspace` (`board`, ordered
   `SkiffOSLayer` list, reference `package_trees`, opt-in `rehearse`,
   `require_approval`, and `sealed_appliance` flags) in `app/os/OSEditorView`.
2. **Build & merge:** `forge/lib/skiffos` builds the SkiffOS boot set from a
   pinned `skiffos` Repo snapshot. `os/image/merge` composes package trees by
   reference without copying payloads, and `os/image/build` bundles the boot
   set and system root under one image tree.
3. **Optional rehearsal & approval:** When enabled, `os/qemu/rehearse.sh` boots
   the image in QEMU and runs the kill, revision, and refusal trials before
   emitting a root-matched rehearsal receipt. An optional human approval gate
   can pause signing until a person approves the diff.
4. **Sign & publish:** `os/image/sign` verifies any wired rehearsal receipt and
   approval gate, signs the image root through `peer.SignWithPeer`, and
   `os/release` publishes the new revision.
5. **Stage & reboot:** `os/system` watches the bound `os/release`, copies only
   blocks the machine lacks, stages any changed boot set through the board's
   `BootSetAdapter`, and follows the configured `RebootPolicy`:
   - `AUTO_LATEST` (default): reboots into the trial as soon as staging finishes.
   - `MANUAL`: holds at `ready_to_reboot` until a person triggers `RequestReboot`.
   - `MAINTENANCE_WINDOW`: holds until the maintenance window opens.
   - `PINNED`: stays on the currently accepted revision.
6. **Boot & recovery:** `spacewave-init` (PID 1 in the initramfs) grows the
   backing store on first boot, pins signers, verifies the selected revision,
   starts `spacewave serve --device-grant`, and renders the on-device
   `StatusScreen` (progress, network state, current revision, rollback reason,
   and QR/pairing recovery without pulling the SD card).

## Development image

`os/devimage` publishes a second kind of image through the same signing path: a root
filesystem with compilers for `s4fs-ns` Sandboxes, without a boot set. Its Flowgraph
builds the tree, stores it as a UnixFS object, names it as an image by reference
(`os/image/name`), then signs and publishes it. A Device opens a release as a
Sandbox root only when its policy approves the signer for that Space, and refuses the
release otherwise. See [devimage/README.md](devimage/README.md).

## Formal models (TLA+)

- `db/unixfs/s4fs/S4FSProtocol.tla` — concurrent read/write page-cache
  protocol, generation fencing, disconnect EIO draining, and `DurableNeverDirty`.
- `os/boot/PersistentBoot.tla` — root selection and store lifetime.
- `os/boot/DataVolume.tla` — first-boot data Volume creation and buffered flush.
- `os/boot/GuestConsole.tla` — PID 1 supervision, daemon restarts, SIGTERM, and
  containment.
- `os/boot/OSEnroll.tla` — signer pinning, key creation, and bootstrap grant
  redemption across power cuts.
- `os/boot/OSRevision.tla` — atomic `accepted`/`trial`/`attempted`/`rolled-back`
  transitions and rollback safety.
