---
title: Read Blocks the CDN Lacks
section: sync
order: 4
summary: Read a CDN Space first and your server's block store second, so a head newer than the last mirror still loads and a reconnect does not fail a checkout.
---

The mirror copies a World to its CDN Space in batches. Between batches, your
server may tell a client about a new revision before the CDN has all the
blocks needed to read it.

Use `cdn_bstore.NewChainedStore` to try the CDN Space first. If a block is
missing, the client reads it from your server's block store.

```go
rpcStore := block_rpc_client.NewBlockStore(
	block_rpc.NewSRPCBlockStoreClient(srpc.NewClient(
		stream_srpc.NewOpenStreamFunc(b, protocolID, "", serverPeer, 0),
	)),
	hashType,
	true, // read only
)
store := cdn_bstore.NewChainedStore(ctx, le, cdnStore, rpcStore)
```

Open a `bucket_lookup.Cursor` over `store` at the newer head. Read the World
as usual. Only blocks missing from the CDN require a read from your server.

## Reconnects

Use `stream_srpc.NewOpenStreamFunc` or another function that opens each RPC on
the current connection. If the connection is down, the function waits for the
next one.

If the connection drops before a read completes, the chained store retries the
read. The delay between attempts grows to at most one second. Retries stop
when the server responds or the read's context ends. This lets a long checkout
continue after a reconnect.

The store retries only interrupted reads. If the server explicitly refuses a
read, the caller gets the error immediately. An interrupted write also returns
an error because the server may already have applied it.
