---
title: Release an App Through a CDN Space
section: plugins
order: 5
summary: Publish your app's release manifests to a CDN Space and sign the launcher's selector only once the Space serves them.
---

Launchers fetch your app's releases from a CDN Space. Set the Space and the
identifiers your launchers mount in `publisher.Deployment`. Then call
`publisher.Release` to publish the local release World to that Space.

```go
d := publisher.Deployment{
	ProjectID:  "myapp",
	ChannelKey: "stable",
	SpaceID:    spaceID,
	CdnBaseURL: "https://cdn.example.com",
}
w, err := publisher.OpenLocalWorld(ctx, le, "release.s4wave", "myapp-release-world", "myapp-release")
// ... build your manifests into w's manifest store, myapp/release/manifests ...
released, err := publisher.Release(ctx, w.Engine, publisher.ReleaseOptions{
	Deployment: d,
	Metadata:   &release.ReleaseMetadata{Version: "1.4.0", Rev: 14},
	ReleaseKey: releaseKey,
	DistKey:    distKey,
	Rev:        14,
	Publish:    cdn_publish.Options{Client: session, OwnerKeyPem: "owner.pem"},
})
```

`Release` stages the channel over the newest release manifest of each
platform, publishes the World, waits for the Space to post the checkpoint
naming it, and only then signs the selector. Serve `released.Signed` where
your launchers fetch their DistConfig.

## Why the order matters

As soon as a launcher verifies a new selector, it fetches the release. If the
CDN still serves the previous root, the launcher won't find the new release.

To prevent that race, `Release` waits until the new root is posted before
signing the selector. Missing manifest content stops the release before any
upload. If an upload or checkpoint fails, you get an error and no selector.

## Retention and rollback

Each release keeps the newest three revisions of every platform's manifest in
the release World and deletes the older ones before staging. Set
`ReleaseOptions.Retain` to keep a different count.

Launchers always choose the highest revision they see, so republishing an
older revision won't roll back an app. Use `publisher.Reissue` to copy a
retained revision, give it a number higher than the platform's latest
revision and release the copy.

```go
released, err := publisher.Reissue(ctx, w.Engine, opts, &bldr_manifest.ManifestMeta{
	ManifestId: "myapp-desktop",
	BuildType:  "release",
	PlatformId: "desktop/linux/amd64",
	Rev:        12,
})
```

The copy shares the original's files, so the rollback uploads almost nothing.
Give `opts.Rev` and `opts.Metadata` new revisions, as for any release.

## The launcher's side

Launchers ignore Release World controllers inside a signed DistConfig, so the
mount belongs in your launcher's host config. `d.HostConfigSet()` returns
those controllers: the CDN World following the Space's root pointer, the
buckets its refs name, and the manifest fetcher over your manifest store.

## Serve and push the selector

A launcher polls its selector URL hourly by default. Serve it from a
`publisher.Selector`, which caches the response for a minute and forwards each
new selector to the clients your server holds connections to:

```go
var sel publisher.Selector
http.Handle("/api/release/config", &sel)

// After each Release or Reissue:
sel.SetReleased(released)

// Per connected client, on the server:
go sel.Forward(ctx, func(ctx context.Context, signed string) error {
	return conn.SendSelector(ctx, signed)
})

// On the client, hand each message to its launcher:
push := publisher.PushToLauncher(pluginBus)
err := push(ctx, signed)
```

`Set` keeps the higher revision, so a late or repeated release never moves
clients back. The launcher verifies a pushed selector as it would a fetched
one and adopts it only above its current revision, so an old or badly signed
message changes nothing.

## Name the deployment once in bldr.star

Your `bldr.star` loads the same configs from the release library in the
vendored Spacewave module. `go mod vendor` copies it with the publisher
package your release tool imports:

```python
load(
    "@go/github.com/s4wave/spacewave/core/release/publisher/release.star",
    "release_deployment",
    "release_launcher_controller_config",
    "release_world_config_set",
)

DEPLOYMENT = release_deployment(
    project_id = "myapp",
    space_id = "01kq...",
    signer_peer_id = "12D3KooW...",
    selector_url = "https://example.com/api/release/config",
    object_key = "myapp/release/manifests",
    cdn_base_url = "https://cdn.example.com",
    root_pointer_base_url = "https://example.com/cdn",
)

manifest("myapp-launcher", builder = "bldr/plugin/compiler/go", rev = 1, config = {
    "goPkgs": ["github.com/s4wave/spacewave/core/provider/spacewave/launcher/controller"],
    "configSet": {"myapp-launcher": config_entry(
        "spacewave/launcher/controller", 1,
        release_launcher_controller_config(DEPLOYMENT),
    )},
    "hostConfigSet": release_world_config_set(DEPLOYMENT),
})
```

For the same inputs, `release_world_config_set` and `d.HostConfigSet()` return
the same controllers. That lets your launcher mount the World your release
tool publishes. Leave `root_pointer_base_url` empty to fetch the root pointer
from the pack host.

If plugins read the World through the host, use
`release_world_serve_config_set` on the host and
`release_world_reader_config_set` on the plugin bus. Only the host bus opens
the CDN connection.
