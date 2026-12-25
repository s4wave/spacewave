# Development image

This package builds the root filesystem that coding agents work in: a Spacewave OS
image with Go, Bun, Node, Rust, Blood, a C compiler, `rg`, Git and the
GuestBridge. A Worker builds and signs the image, and publishes it as an
`os/release`. An `s4fs-ns` Sandbox that names the release as its root starts from
the image the release currently points to.

The image is for `linux/amd64`. It takes its base from Debian, because cgo, the Go
race detector, Rust and Blood all need a native C compiler, which Buildroot does
not put in an image. It has no kernel or boot set, so it cannot start a machine.

## Contents

[lock-amd64.json](lock-amd64.json) pins every download by URL and SHA-256. To
change a version, edit the constants in [gen/main.go](gen/main.go) and regenerate
the lock on a machine with `gpgv` and Debian's archive keyring:

```sh
go run ./os/devimage/gen
```

The programs built from our own sources come from a *tools tree*, a UnixFS object
with these entries, all built for `linux/amd64`:

| Entry | Source | Installed as |
| --- | --- | --- |
| `blood/` | a Linux release of our Blood fork: `blood` with `std-store/` beside it | `/opt/blood` |
| `spacewave-git` | `./cmd/spacewave-git` | `/usr/bin/git` |
| `spacewave-guestbridge` | `./os/cmd/spacewave-guestbridge` | `/usr/bin/spacewave-guestbridge` |

Debian's Git moves to `/usr/libexec/spacewave/git`, where `spacewave-git` finds it.

## Publish

Put the tools in a Space, then start the build:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o tools/ ./cmd/spacewave-git ./os/cmd/spacewave-guestbridge
cp -r /path/to/blood-release tools/blood
spacewave object create --type fs dev-tools
spacewave fs sync ./tools spacewave:dev-tools

spacewave flowgraph dev-image os/dev --tools dev-tools --cluster forge/cluster
```

The command prints the run to watch. The run stores the image as `os/dev-system`,
which keeps its blocks in the Space, and moves `os/dev` to it. An image takes about
2.5 GB of the Space's block storage. A second build from the same lock and tools
reuses the first one.

The Worker's peer signs the image. Each Device that starts Sandboxes from it must
approve that peer. `approve` replaces the Space's whole launch approval, so repeat
the options the Device already grants:

```sh
spacewave device policy launch approve --space SPACE_ID --allow-image-signer PEER_ID
```

A new release reaches the Sandboxes that start after it. A running Sandbox keeps
the image it started with.

## Work offline

A development Sandbox has no network. It builds from caches that the Worker keeps
for each repository, which a separate run fills first:

```sh
spacewave sandbox create sandbox/work --backend s4fs-ns --release os/dev \
  --repo repo/app --workdir worktree/app --ignore node_modules --ignore .blood
spacewave sandbox fill-cache sandbox/work --cluster forge/cluster
```

`--ignore` keeps a directory on the Worker instead of in the Space: Bun installs
packages into `node_modules`, and Blood into `.blood`.

The fill runs in the same image with the same root, Workdir and caches, but it
cannot change the Workdir. A tool that installs into the Workdir needs its
directory ignored: a fill that runs Bun fails without `--ignore node_modules`.
Its only network access is an HTTPS proxy that connects to the package
registries and refuses every other host. In a Cluster with several Workers, pass
`--worker` to fill the caches of the Worker that will run the Sandbox.

## Test

`go test ./os/devimage/...` builds a small image from made-up packages.
`TestAssembleImage` builds the real one from its lock when `DEVIMAGE_TOOLS` names a
tools directory and `DEVIMAGE_OUT` an empty directory for the result.
