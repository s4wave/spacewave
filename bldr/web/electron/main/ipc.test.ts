import { ChannelStream } from 'starpc'
import { afterEach, describe, expect, it, vi } from 'vitest'

const { MockMessageChannelMain, MockMessagePortMain } = vi.hoisted(() => {
  type Listener = (ev: { data: unknown; ports: MockPort[] }) => void

  // MockPort mimics Electron's MessagePortMain EventEmitter contract.
  class MockPort {
    private readonly listeners = new Set<Listener>()
    public readonly posts: Array<{
      data: unknown
      ports?: MockPort[]
    }> = []
    public readonly postMessage = vi.fn((data: unknown, ports?: MockPort[]) => {
      this.posts.push({ data, ports })
    })
    public readonly start = vi.fn()
    public readonly close = vi.fn()

    public on(event: string, listener: Listener): this {
      if (event === 'message') {
        this.listeners.add(listener)
      }
      return this
    }

    public removeAllListeners(event?: string): this {
      if (!event || event === 'message') {
        this.listeners.clear()
      }
      return this
    }

    public emitMessage(data: unknown, ports: MockPort[] = []): void {
      for (const listener of Array.from(this.listeners)) {
        listener({ data, ports })
      }
    }
  }

  class MockChannel {
    public readonly port1 = new MockPort()
    public readonly port2 = new MockPort()
  }

  return {
    MockMessageChannelMain: MockChannel,
    MockMessagePortMain: MockPort,
  }
})

vi.mock('electron', () => ({
  MessageChannelMain: MockMessageChannelMain,
  MessagePortMain: MockMessagePortMain,
}))

import { messagePortMainToMessagePort } from './ipc.js'

describe('electron main ipc port adapters', () => {
  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('never passes ArrayBuffers in the MessagePortMain transfer list', async () => {
    // Adapt a mock MessagePortMain to a main-process Node MessagePort.
    const portMain = new MockMessagePortMain()
    const mainPort = messagePortMainToMessagePort(
      portMain as unknown as Electron.MessagePortMain,
    )

    // Post a standalone Uint8Array payload from main toward the renderer.
    const payload = new Uint8Array([10, 20, 30, 40])
    mainPort.postMessage({ from: 'runtime', data: payload })

    // Wait for the Node MessageChannel hop to invoke portMain.postMessage.
    await vi.waitFor(() => {
      expect(portMain.posts).toHaveLength(1)
    })

    // Confirm no transfer list was passed for the ArrayBuffer payload.
    expect(portMain.posts[0].ports).toBeUndefined()
    expect(
      Array.from((portMain.posts[0].data as { data: Uint8Array }).data),
    ).toEqual([10, 20, 30, 40])
    mainPort.close()
  })

  it('logs and fails ChannelStream when MessagePortMain delivers null', async () => {
    // Attach a ChannelStream to the adapted Node MessagePort.
    const errorSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
    const portMain = new MockMessagePortMain()
    const mainPort = messagePortMainToMessagePort(
      portMain as unknown as Electron.MessagePortMain,
    )
    const stream = new ChannelStream<Uint8Array>('web-runtime', mainPort, {
      remoteOpen: true,
    })

    // Simulate Electron MessagePortMain delivering null for a dropped packet.
    portMain.emitMessage(null)

    // Verify ChannelStream fails immediately with the protocol error and closes the port.
    await expect(
      (async () => {
        for await (const _chunk of stream.source) {
          // Wait for stream failure.
        }
      })(),
    ).rejects.toThrow(/non-object message.*got null/)
    expect(errorSpy).toHaveBeenCalledOnce()
    expect(portMain.close).toHaveBeenCalledOnce()
  })
})
