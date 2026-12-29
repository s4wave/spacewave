import { afterEach, describe, expect, it, vi } from 'vitest'

import { installOPFSBroadcastHelpers } from './go-process.js'

afterEach(() => {
  vi.unstubAllGlobals()
  const g = globalThis as Record<string, unknown>
  delete g.BLDR_OPFS_BROADCAST_CHANNEL_NEW
  delete g.BLDR_OPFS_BROADCAST_SEND
  delete g.BLDR_OPFS_BROADCAST_CLOSE
})

describe('installOPFSBroadcastHelpers', () => {
  it('posts encoded invalidations without a Go-side method call', () => {
    // Stub BroadcastChannel with a recording implementation.
    const channels: FakeBroadcastChannel[] = []

    class FakeBroadcastChannel {
      public readonly name: string
      public readonly messages: Uint8Array[] = []
      public closed = false

      constructor(name: string) {
        this.name = name
        channels.push(this)
      }

      public postMessage(msg: Uint8Array) {
        this.messages.push(msg)
      }

      public close() {
        this.closed = true
      }
    }

    vi.stubGlobal('BroadcastChannel', FakeBroadcastChannel)

    // Install the OPFS broadcast helpers onto globalThis.
    installOPFSBroadcastHelpers()
    const g = globalThis as typeof globalThis & {
      BLDR_OPFS_BROADCAST_CHANNEL_NEW?: (name: string) => BroadcastChannel
      BLDR_OPFS_BROADCAST_SEND?: (
        channel: BroadcastChannel,
        shardID: number,
        generationHi: number,
        generationLo: number,
      ) => void
      BLDR_OPFS_BROADCAST_CLOSE?: (channel: BroadcastChannel) => void
    }

    // Open a channel, send one encoded shard generation message, and close it.
    const channel = g.BLDR_OPFS_BROADCAST_CHANNEL_NEW?.('hydra-blockshard-gen')
    if (!channel) {
      throw new Error('broadcast channel helper was not installed')
    }
    g.BLDR_OPFS_BROADCAST_SEND?.(channel, 0x8003, 0xfedcba98, 0x76543210)
    g.BLDR_OPFS_BROADCAST_CLOSE?.(channel)

    // Verify the channel recorded the expected big-endian payload and closed.
    expect(channels).toHaveLength(1)
    expect(channels[0].name).toBe('hydra-blockshard-gen')
    expect(channels[0].messages).toHaveLength(1)
    expect(Array.from(channels[0].messages[0])).toEqual([
      0x80, 0x03, 0xfe, 0xdc, 0xba, 0x98, 0x76, 0x54, 0x32, 0x10,
    ])
    expect(channels[0].closed).toBe(true)
  })
})
