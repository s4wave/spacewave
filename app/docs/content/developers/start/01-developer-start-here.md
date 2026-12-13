---
title: Developer Start Here
section: start
order: 1
summary: Choose between adding sync to your app, building a plugin for a Space and contributing to Spacewave.
---

Choose the setup that fits where your code will run.

- **A live TypeScript application.** The `spacewave` npm package gives your own
  Node server and browser clients typed collections that update live. You do
  not need the Spacewave app. Start with [Build a Live
  Application](/docs/developers/sync/build-a-live-application).
- **A plugin that runs inside a Space.** A Space is a user's container for one
  project, and a plugin adds new kinds of items to it. Start with [Build a
  Plugin](/docs/developers/plugins/build-a-plugin).
- **A change to Spacewave itself.** Read the model below, then the pages under
  Objects, SDK and RPC, and Contributing.

## The model

Spacewave syncs each Space as a shared object across devices. Within the
Space, individual items such as canvases are stored in a database of typed
objects called the World. Hydra is the storage layer that manages the World.

If two people open the same canvas on different devices, both devices will
use the same object key to load the drawing. The object's type determines
which editor can display it.

When you add a type, register an ObjectType that takes an object key and
exposes a typed RPC interface. The viewer uses that resource to read and
edit the drawing and watch for changes from the other device. Every type
needs at least one viewer or command.

If you want people to start drawing as soon as they create a Space, add a
Quickstart that puts a canvas in it.

## Put code in the right layer

- The SDK and core packages hold protocol, storage, and resource behavior.
- The app packages hold product viewers, routes, Quickstarts, and commands.
- Plugin packages hold features that load from a manifest, the versioned
  package a plugin ships as. They register ObjectTypes, viewers, Quickstarts,
  or resources while they run.

Keep rules about stored data in a resource, an ObjectType, or a Space operation,
not in a route or a viewer.

## Add a new kind of object

1. Define or reuse the ObjectType and the World operation that creates the
   object.
2. Expose a typed resource for reads, writes, and watch streams.
3. Register a viewer for the ObjectType.
4. Add a wizard if users should create the object from inside a Space.
5. Add a Quickstart only if the object is useful as the first thing in a new
   Space.
6. Package it as a plugin if it should load on demand.

## Load data in React

Use the Resource SDK hooks for server state. `useResource` manages the lifetime
of a resource handle. `useStreamingResource` follows a watch RPC. Do not load
resource state with a raw `useEffect` and `useState`. See [Resource SDK and
Watch RPCs](/docs/developers/sdk/resource-sdk-and-watch-rpcs).

## Build and run the CLI

`bun run build:cli` builds the native CLI into `bin/spacewave`.
`bun run cli:local -- <command>` runs it against a state directory at
`./.spacewave`. For docs or viewer work, run focused tests before broad checks.
