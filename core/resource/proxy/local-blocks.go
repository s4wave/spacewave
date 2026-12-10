//go:build !js

package proxy

import (
	"context"
	stderrors "errors"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/s4db"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
)

const (
	// ReadPlaneNone indicates no attached target is serving reads.
	ReadPlaneNone = "none"
	// ReadPlaneSRPC indicates all reads travel over the target's SRPC connection.
	ReadPlaneSRPC = "srpc"
	// ReadPlaneS4DBRO indicates same-machine reads accelerate via s4db ReadOnly.
	ReadPlaneS4DBRO = "s4db_ro"
)

// ReadPlane reports the active read plane ("none", "srpc", or "s4db_ro").
func (c *Client) ReadPlane() string {
	var plane string
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		plane = c.readPlane
	})
	return plane
}

// LocalVolumes returns a snapshot of the verified same-machine .s4wave Volumes.
func (c *Client) LocalVolumes() []volume_s4db.VolumeIdentity {
	var out []volume_s4db.VolumeIdentity
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if len(c.localVolumes) > 0 {
			out = append([]volume_s4db.VolumeIdentity(nil), c.localVolumes...)
		}
	})
	return out
}

// CloseLocalPool releases all pooled read-only s4db handles held by this client.
func (c *Client) CloseLocalPool() error {
	// Swap out the pool under bcast so Close runs without holding the lock.
	var oldPool *volume_s4db.ReadOnlyPool
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		oldPool = c.localPool
		c.localPool = nil
	})
	if oldPool == nil {
		return nil
	}
	return oldPool.Close()
}

// blockCacheKey returns a binary cache key for ref without Base58 encoding.
func blockCacheKey(ref *block.BlockRef) string {
	raw := ref.GetHash().GetHash()
	if len(raw) == 0 {
		return ""
	}
	return string(raw)
}

// ReadBlockLocal fetches an immutable content-addressed block from BlockCache
// first, then directly from verified same-machine s4db ReadOnly Volumes without
// an IPC round trip. Returns (nil, false) when callers should fall back to SRPC.
func (c *Client) ReadBlockLocal(ctx context.Context, ref *block.BlockRef) ([]byte, bool) {
	return c.readBlockLocalWithKey(ctx, ref, blockCacheKey(ref))
}

// readBlockLocalWithKey implements ReadBlockLocal using a precomputed cache key.
func (c *Client) readBlockLocalWithKey(ctx context.Context, ref *block.BlockRef, key string) ([]byte, bool) {
	// Serve immutable blocks immediately from the in-memory BlockCache on hit.
	if key == "" {
		return nil, false
	}
	if data, ok := c.blocks.Get(key); ok {
		return data, true
	}

	// Snapshot the verified local Volume list, pool, and last-winning index under bcast.
	var vols []volume_s4db.VolumeIdentity
	var pool *volume_s4db.ReadOnlyPool
	var startIdx int
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if c.readPlane != ReadPlaneS4DBRO || len(c.localVolumes) == 0 {
			return
		}
		vols = c.localVolumes
		pool = c.localPool
		startIdx = c.lastHitVol
	})
	if len(vols) == 0 || pool == nil {
		return nil, false
	}

	// Probe each local Volume starting from the last-winning Volume for O(1) hit.
	// Transient ErrSlotsFull spills only this read to SRPC without demoting readPlane.
	permanentFallbackCount := 0
	for offset := range len(vols) {
		idx := (startIdx + offset) % len(vols)
		data, exists, err := pool.ReadBlock(ctx, vols[idx], ref)
		if err != nil {
			if stderrors.Is(err, volume_s4db.ErrFallbackToSRPC) && !stderrors.Is(err, s4db.ErrSlotsFull) {
				permanentFallbackCount++
			}
			continue
		}
		if exists {
			c.blocks.PutOwned(key, data)
			if idx != startIdx {
				c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
					if idx < len(c.localVolumes) {
						c.lastHitVol = idx
					}
				})
			}
			return data, true
		}
	}

	// Demote readPlane to SRPC only when every local Volume reports permanent fallback.
	if permanentFallbackCount == len(vols) {
		c.bcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
			if c.readPlane == ReadPlaneS4DBRO {
				c.readPlane = ReadPlaneSRPC
				bcast()
			}
		})
	}
	return nil, false
}

// ReadBlock fetches ref from local BlockCache or s4db.ReadOnly first, falling
// back transparently to srpcFetch on remote targets, cache misses, or fallback errors.
func (c *Client) ReadBlock(
	ctx context.Context,
	ref *block.BlockRef,
	srpcFetch func(context.Context, *block.BlockRef) ([]byte, error),
) ([]byte, error) {
	// Compute the binary cache key once and try local BlockCache / s4db.ReadOnly first.
	key := blockCacheKey(ref)
	if data, ok := c.readBlockLocalWithKey(ctx, ref, key); ok {
		return data, nil
	}
	data, err := srpcFetch(ctx, ref)
	if err != nil {
		return nil, err
	}
	if key != "" {
		c.blocks.PutOwned(key, data)
	}
	return data, nil
}
