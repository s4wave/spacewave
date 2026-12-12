---
title: Serve Private CDN Spaces
section: sync
order: 3
summary: Let a client read, and optionally write, one private CDN Space straight from the bucket with a short-lived grant.
---

A private CDN Space uses a bucket that blocks anonymous reads. Your server
keeps the bucket key and issues a `CdnSpaceGrant` to each client. The grant
lasts a few hours and covers only the key prefix for that Space.

Clients download packs directly from the bucket using the grant. Your server
never relays the contents of a pack. If a client also needs to publish to
the Space, you can issue a grant that allows it.

## Keep public and private content on separate volumes

A volume serves any block it holds to anyone who names the block's hash. If
one volume holds both public and private Spaces, a reader allowed one block
can ask for any other block by hash. Put private Spaces in their own bucket,
or at least under a writer prefix that no public grant or public CDN path
covers, and keep them on their own server volume.

## Issue grants

`core/cdn/hosting/grant` issues grants for the Spaces a `cdn_writer.Writer` owns.
`cdn_grant.NewB2` mints B2 native download authorizations; its application key
stays on your server.

```go
b2, err := cdn_grant.NewB2(cdn_grant.B2Config{
	KeyID:          keyID,
	ApplicationKey: appKey,
	BucketID:       bucketID,
	BucketName:     "my-private-spaces",
})
if err != nil {
	return err
}
issuer := &cdn_grant.Issuer{Writer: writer, Downloads: b2}

// Your app decides who may hold which grant.
grant, err := issuer.Issue(ctx, spaceID, holderPeerID, mayWrite)
```

A grant lasts `cdn_grant.DefaultTTL`, twelve hours, unless you set `TTL`. With
`mayWrite` set, `Issue` also admits the holder as a writer of the Space until
the grant expires, so the holder signs its own checkpoints.

## Read with a grant

Set `privateSpace` on the CDN World controller. It then reads packs only
through grants, and `cdnBaseUrl` serves just the root pointer:

```yaml
engineId: my-private-content
spaceId: 01kpn3x0y79yr94ps1yae206vp
cdnBaseUrl: https://app.example.com/cdn
privateSpace: true
```

The controller asks the bus for grants with the `LookupCdnSpaceGrants`
directive. Resolve it on the client with a `cdn_bstore.GrantSource` that fetches
a fresh grant from your server:

```go
src := cdn_bstore.GrantSourceFunc(func(ctx context.Context, spaceID string) (*cdn.CdnSpaceGrant, error) {
	return myAPI.SpaceGrant(ctx, spaceID)
})
```

The reader starts renewing a grant when three quarters of its lifetime have
passed. Reads continue with the existing grant while it's valid. If renewal
fails, the reader tries again a few seconds later.

A 401 or 403 response from the bucket means the reader must discard the grant.
It requests a new one on the next read.

## Publish with a grant

To publish, pass the same `GrantSource` as `Grants` to `cdn_mirror.Mirror`.
If you see “the grant does not allow publishing to the Space”, check that
the grant includes `mayWrite`.

The mirror fetches a grant before its first request. It renews the grant
before each pack upload and again before the checkpoint so it can check that
the publisher still has access.
