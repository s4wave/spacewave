import { afterEach, describe, expect, it } from 'vitest'
import { pushable } from 'it-pushable'
import { HandleStreamCtr } from 'starpc'

import { AcceptedPluginStreams } from './accepted-plugin-streams.js'

const packet = (text: string) => new TextEncoder().encode(text)

describe('AcceptedPluginStreams', () => {
  const ports: MessagePort[] = []
  afterEach(() => {
    for (const port of ports.splice(0)) port.close()
  })

  // openStream opens one stream to a plugin that records what it receives.
  function openStream() {
    const ctr = new HandleStreamCtr()
    const streams = new AcceptedPluginStreams(ctr)
    const plugin = Promise.withResolvers<MessagePort>()
    streams.setAccept((port) => {
      ports.push(port)
      plugin.resolve(port)
    })

    const requests = pushable<Uint8Array>({ objectMode: true })
    const replies: string[] = []
    const served = ctr.handleStreamFunc({
      source: requests,
      sink: async (source) => {
        for await (const reply of source) {
          replies.push(new TextDecoder().decode(reply))
        }
      },
      close: async () => {},
      abort: () => {},
    })
    return { ctr, streams, plugin: plugin.promise, requests, replies, served }
  }

  // nextMessage waits for the next message the plugin receives.
  function nextMessage(port: MessagePort): Promise<unknown> {
    return new Promise((resolve) => {
      port.onmessage = (event) => resolve(event.data)
    })
  }

  it('delivers a reply that the plugin sends after the caller stops writing', async () => {
    const { plugin, requests, replies, served } = openStream()
    const port = await plugin
    requests.end()
    expect(await nextMessage(port)).toBeNull()

    port.postMessage(packet('late reply'))
    port.postMessage(null)
    await served
    expect(replies).toEqual(['late reply'])
  })

  it('ends active streams and refuses later ones once the run ended', async () => {
    const { ctr, streams, plugin, served } = openStream()
    const port = await plugin
    const message = nextMessage(port)
    streams.end(new Error('plugin exited'))
    expect(await message).toBeNull()
    await served

    // A plugin that ended cannot accept streams again.
    streams.setAccept(() => {})
    await expect(
      ctr.handleStreamFunc({
        source: pushable<Uint8Array>({ objectMode: true }),
        sink: async () => {},
        close: async () => {},
        abort: () => {},
      }),
    ).rejects.toThrow('plugin exited')
  })
})
