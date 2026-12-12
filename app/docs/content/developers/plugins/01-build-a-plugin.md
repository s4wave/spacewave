---
title: Build a Plugin
section: plugins
order: 1
summary: Set up a plugin project, register what it adds to a Space, and test it against a running Space.
---

To add a new kind of item to a Space, register an ObjectType for reading and
changing its data and a viewer for displaying it. If you want users to start
with a new Space that already contains the item, add a Quickstart. A plugin
can also register resources and host controllers.

Build the plugin with Bldr, Spacewave's build system and plugin runtime.
Bldr packages the compiled code and assets into a versioned bundle called a
manifest. At runtime, Bldr's PluginHost loads that manifest.

This page covers the project setup and the registrations every plugin needs.
The next pages cover [typed collection
apps](/docs/developers/plugins/typed-collection-apps), [building and editing a
plugin inside a Space](/docs/developers/plugins/build-and-edit-in-a-space),
and [how manifests load](/docs/developers/plugins/manifests-and-plugin-lifecycle).

## Project config

List the manifests you want to build in the Bldr project config. For each
manifest, specify a builder controller config, a revision and a description.

The project config also holds the project ID, the plugins to start, build
configs, remotes, publish settings and the list of projects it extends.

Choose the compiler that matches where the plugin runs:

- The JS/TS plugin compiler builds backend modules that run in a WebWorker and
  frontend modules that run in the page, with Vite or esbuild.
- The Go plugin compiler scans the Go packages you list for controller
  factories. It applies `config_set` on the plugin's bus and can apply
  `host_config_set` on the plugin host's bus.
- The web plugin compiler packages renderers and native apps.

## Register what the plugin adds

For a new kind of item, the plugin registers its ObjectType, its viewer, and
any Quickstart for it.

Viewers from plugins are added after the base and product viewers. A viewer
registered for an exact type wins over one registered for a prefix or for all
types.

A plugin that only displays objects some other code writes registers viewers
and nothing else. Its backend entrypoint can be `defineViewerPlugin`, which
registers each viewer while the backend runs and removes them when it stops:

```ts
import { defineViewerPlugin } from '@go/github.com/s4wave/spacewave/sdk/plugin/viewer-plugin.js'

export default defineViewerPlugin([
  {
    typeId: 'example/*',
    viewerName: 'Example record',
    componentId: 'example.record',
    entry: 'viewer/RecordViewer.tsx',
  },
])
```

List each `entry` as a frontend module in the manifest, so the build includes
it.

Pass the object wizards as the second argument. Each wizard appears in the
Space's Create Object list while the plugin runs. Set `createOpId` to the
World operation that creates the object. Use `keyPrefix` and
`defaultNamePattern` to choose its key and name.

The app passes a `CreateObjectOpArgs` message from
`@s4wave/sdk/world/wizard/wizard.pb.js` to the operation. Fields 1 through 4
contain the object's key, name, creation time and optional wizard
configuration, respectively.

Your handler can decode that message directly. You can also use a message with
matching field numbers and types, as the Scenes plugin does for
`CreateSceneOp`.

What if your operation already uses field 3 for something else? For example,
`CreateTimelineOp` expects a timebase there. In that case, register a builder
for the operation's `createOpId` in `app/space/create-op-builders.ts`.

If the plugin's Quickstart creates a Space, return the required plugin IDs and
the index path from the Quickstart. Spacewave saves them in the Space settings,
so the Space loads the plugin and opens the right object.

## Test against a running Space

Build the manifest with Bldr, then import it and add it to a Space with the
CLI:

```sh
spacewave plugin import-manifest --db ./.bldr --manifest-id <id>
spacewave plugin add <manifest-id> --space <space-id>
spacewave plugin list --space <space-id>
```

`plugin import-manifest` copies a built manifest into the local plugin store.
`plugin add` writes the manifest ID into the Space's settings. `plugin list`
shows whether each plugin is loading or loaded, and the rev of the manifest it
runs.
