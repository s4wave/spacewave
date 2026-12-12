---
title: Serve CDN Space Pointers
section: sync
order: 2
summary: Serve a public CDN Space's root pointer from your own server while its packs stay on the CDN.
---

A CDN can keep serving an existing pack after you publish a commit because
its contents stay the same. The root pointer changes with each commit, so it
needs a different cache rule.

Each pack contains blocks and gets its name from its contents. The root
pointer, `root.packedmsg`, identifies the signed checkpoint and lists the
packs to fetch. Readers can fetch the pointer and the packs from separate
hosts so you can set cache rules independently.

## Where a reader looks

A reader is given a CDN base URL for packs and, optionally, a pointer base URL.
`cdn_bstore.RootPointerBaseURL` picks the pointer base when it is set and the
CDN base otherwise. The CDN World controller and the CDN block store take it as
`rootPointerBaseUrl`:

```yaml
engineId: my-app-content
spaceId: 01kpn3x0y79yr94ps1yae206vp
cdnBaseUrl: https://cdn.example.com
rootPointerBaseUrl: https://app.example.com/cdn
```

The reader fetches `{pointer base}/{spaceId}/root.packedmsg` and the packs
under `{cdn base}/{spaceId}/packs/`.

## Cache rules

| Object         | Cache-Control                         | Why                                  |
|---|---|---|
| `root.packedmsg` | `no-cache` with a strong `ETag`       | A commit must reach the next poll.   |
| `packs/...`    | `public, max-age=31536000, immutable` | A pack's ID names its bytes.         |

A reader revalidating the pointer with `If-None-Match` gets `304 Not Modified`
until the pointer moves, so a poll costs one small request.

## Serve the pointer from your server

`core/cdn/hosting/rootserve` serves pointers with those rules. Mount it under the
pointer base and tell it each new pointer after its commit is durable:

```go
roots := cdn_rootserve.NewHandler("https://cdn.example.com", nil)
mux.Handle("/cdn/", http.StripPrefix("/cdn", roots))

// After the commit that produced ptr is durable:
if err := roots.SetOwned(ptr); err != nil {
	return err
}
```

For Spaces you write, the handler serves the root pointer from memory. For
other Spaces, it checks the cached pointer against the origin you passed to
`NewHandler`.

If the origin is temporarily unreachable, readers can still use the cached
pointer. The handler discards it if the origin reports that the Space is
gone.

If you host the packs yourself, wrap your handler with
`cdn_rootserve.ImmutablePacks` to let clients cache them for a year. For a
bucket behind a CDN, the same `Cache-Control` value goes into the object's
metadata when the pack is written.
