import { ChannelStream } from 'starpc'
import { afterEach, describe, expect, it, vi } from 'vitest'

import {
  type MessagePortBridge,
  type MessagePortBridgeCallback,
  messagePortBridgeToMessagePort,
  messagePortToMessagePortBridge,
} from './message-port-bridge.js'

type RecordedPost = {
  data: unknown
  transfer?: readonly unknown[]
}

// SpyMessagePort records every postMessage call and its transfer list.
class SpyMessagePort {
  public onmessage: ((ev: MessageEvent) => void) | null = null
  public readonly posts: RecordedPost[] = []
  public readonly postMessage = vi.fn(
    (data: unknown, transfer?: readonly unknown[]) => {
      this.posts.push({ data, transfer })
    },
  )
  public readonly start = vi.fn()
  public readonly close = vi.fn()
}

// installSpyMessageChannel replaces global MessageChannel with spy ports.
function installSpyMessageChannel(): Array<{
  port1: SpyMessagePort
  port2: SpyMessagePort
}> {
  const channels: Array<{ port1: SpyMessagePort; port2: SpyMessagePort }> = []

  class SpyMessageChannel {
    public readonly port1 = new SpyMessagePort()
    public readonly port2 = new SpyMessagePort()

    public constructor() {
      channels.push({ port1: this.port1, port2: this.port2 })
    }
  }

  vi.stubGlobal('MessageChannel', SpyMessageChannel)
  return channels
}

describe('message-port-bridge', () => {
  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  it('posts Uint8Array payloads without transferring ArrayBuffers or detaching sender buffers', async () => {
    // Capture the bridge callback and wrap it with messagePortBridgeToMessagePort.
    const channels = installSpyMessageChannel()
    let bridgeCb: MessagePortBridgeCallback<Record<string, unknown>> | undefined
    const bridge: MessagePortBridge<Record<string, unknown>> = {
      start: (cb) => {
        bridgeCb = cb
      },
      write: vi.fn(),
      close: vi.fn(),
    }
    const localPort = messagePortBridgeToMessagePort(bridge)

    // Send a standalone Uint8Array payload across the bridge.
    const payload = new Uint8Array([1, 2, 3, 4])
    const nestedBridge: MessagePortBridge<unknown> = {
      start: vi.fn(),
      write: vi.fn(),
      close: vi.fn(),
    }
    bridgeCb?.({ data: payload })
    bridgeCb?.({ openStream: true, data: payload }, [nestedBridge])

    // Assert no ArrayBuffer is placed in any transfer list and the buffer stays intact.
    expect(localPort).toBe(channels[0].port1)
    expect(channels[0].port2.posts).toHaveLength(2)
    expect(channels[0].port2.posts[0].transfer).toBeUndefined()
    expect(channels[0].port2.posts[1].transfer).toEqual([channels[1].port1])
    expect(payload.buffer.byteLength).toBe(4)
  })

  it('keeps sender ArrayBuffers attached when writing through messagePortToMessagePortBridge', async () => {
    // Connect a real MessageChannel through messagePortToMessagePortBridge.
    const channel = new MessageChannel()
    const bridge = messagePortToMessagePortBridge<{ data: Uint8Array }>(
      channel.port1,
    )
    const received = new Promise<{ data: Uint8Array }>((resolve) => {
      channel.port2.onmessage = (ev) => resolve(ev.data)
      channel.port2.start()
    })

    // Write a standalone Uint8Array and wait for delivery on the peer port.
    const payload = new Uint8Array([9, 8, 7, 6])
    bridge.write({ data: payload })
    const delivered = await received

    // Verify the payload arrived intact and the sender buffer was not detached.
    expect(Array.from(delivered.data)).toEqual([9, 8, 7, 6])
    expect(payload.buffer.byteLength).toBe(4)
    expect(Array.from(payload)).toEqual([9, 8, 7, 6])
    bridge.close()
    channel.port2.close()
  })

  it('logs and tears down ChannelStream when a null message arrives on the bridge', async () => {
    // Wire a ChannelStream to the MessagePort created by messagePortBridgeToMessagePort.
    const errorSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
    let bridgeCb: MessagePortBridgeCallback<unknown> | undefined
    const bridgeWrite = vi.fn()
    const bridgeClose = vi.fn()
    const localPort = messagePortBridgeToMessagePort({
      start: (cb) => {
        bridgeCb = cb
      },
      write: bridgeWrite,
      close: bridgeClose,
    })
    const stream = new ChannelStream<Uint8Array>('main-peer', localPort, {
      remoteOpen: true,
    })

    // Deliver a null payload simulating a dropped Electron MessagePortMain packet.
    bridgeCb?.(null)

    // Require the stream source to reject loudly rather than hanging.
    await expect(
      (async () => {
        for await (const _chunk of stream.source) {
          // Wait for stream failure.
        }
      })(),
    ).rejects.toThrow(/non-object message.*got null/)
    expect(errorSpy).toHaveBeenCalledOnce()
    expect(bridgeClose).toHaveBeenCalledOnce()
    expect(bridgeWrite).toHaveBeenCalledWith(
      expect.objectContaining({
        closed: true,
        teardown: true,
      }),
    )
  })
})
