---
title: Resource SDK and Watch RPCs
section: sdk
order: 1
summary: Hold server objects through Resource SDK handles, release them on time, and follow changing state with watch RPCs.
---

Use the Resource SDK whenever your app reads or changes backend state. For
example, when you open a file, the server supplies a resource ID. The
TypeScript client wraps that ID in a typed handle with methods for the file.
The same pattern applies to a Space or any other server object. Release each
handle when you're done with it.

## How it works on the wire

`ResourceService` has three calls:

- `ResourceClient` opens a session with the server, called a generation, and
  carries the `Adopt` and `Release` messages in order.
- `ResourceRpc` routes RPC streams to a resource.
- `ResourceAttach` passes resources the client created to server calls.

The client sends `Adopt` when it takes its first local reference to a
resource. When it drops the last reference, it sends `Release` over the same
`ResourceClient` stream.

If the server returns a child resource, the parent holds it until the client
adopts it. Releasing the parent also releases any children still waiting for
adoption. Closing the stream releases every resource in that generation.

## TypeScript resources

When you extend `Resource`, build your service clients from
`resourceRef.client` and expose typed methods on the handle.

If you only need the handle within a block, declare it with `using`. At the
end of the block, TypeScript calls `[Symbol.dispose]` for you. For a longer
lifetime, call `release()` when you're done or register cleanup in a hook.

```ts
using root = new Root(rootRef)
using child = root.getResourceRef().createResource(id, SomeHandle)
```

## React hooks

If your component needs a resource handle or loads data asynchronously just
once, use `useResource`. The factory receives a `cleanup` callback. Register
any handles you'll need to release with that callback.

For a watch RPC, use `useStreamingResource`. It subscribes to an
`AsyncIterable` and updates the value as each result arrives. If the parent
or any dependency changes, the hook stops the old stream.

After a reconnect, you need fresh resources. The root-resource hooks that
track `connectionGeneration` drop the old resources and create new ones for
you.

## When to watch

Use a watch RPC for state that can change from another tab, a CLI command, the
background service, or a plugin. Current examples include Canvas state, Chat
messages, Git worktree status, billing state, UnixFS directory entries, and
session sync status.

Use a unary `Get*` call for a one-time read or for data that never changes.
Always pass on the `AbortSignal` you receive from the hook or the caller.
