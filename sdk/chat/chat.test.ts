import { describe, expect, it, vi } from 'vitest'
import type { ClientResourceRef } from '@aptre/bldr-sdk/resource/client.js'
import { Client as SRPCClient } from 'starpc'

import { ChatHandle } from './chat.js'

const updateModeratorsMock = vi.hoisted(() => vi.fn())
const watchChannelInfoMock = vi.hoisted(() => vi.fn())

vi.mock('./rpc/rpc_srpc.pb.js', () => ({
  ChatResourceServiceClient: class {
    UpdateModerators = updateModeratorsMock
    WatchChannelInfo = watchChannelInfoMock
  },
}))

function buildResourceRef(resourceId = 1): ClientResourceRef {
  return {
    resourceId,
    released: false,
    releaseReason: null,
    onReleased: () => () => {},
    client: new SRPCClient(),
    createRef: (id) => buildResourceRef(id),
    createResource(id, ResourceClass, ...args) {
      return new ResourceClass(buildResourceRef(id), ...args)
    },
    release: vi.fn(),
    [Symbol.dispose]: vi.fn(),
  }
}

describe('ChatHandle moderators', () => {
  it('sends one change with copies of both lists', async () => {
    updateModeratorsMock.mockResolvedValueOnce({ moderators: ['alice', 'bob'] })
    const chat = new ChatHandle(buildResourceRef())
    const add = ['bob']
    const remove = ['carol']
    const signal = new AbortController().signal

    const resp = await chat.updateModerators(add, remove, signal)

    expect(resp.moderators).toEqual(['alice', 'bob'])
    const [req, passedSignal] = updateModeratorsMock.mock.calls[0] ?? []
    expect(req).toEqual({ add: ['bob'], remove: ['carol'] })
    expect(req.add).not.toBe(add)
    expect(passedSignal).toBe(signal)
  })

  it('rejects with the server error', async () => {
    updateModeratorsMock.mockRejectedValueOnce(
      new Error('only a space owner changes chat moderators'),
    )
    const chat = new ChatHandle(buildResourceRef())

    await expect(chat.updateModerators(['bob'], [])).rejects.toThrow(
      'only a space owner changes chat moderators',
    )
  })

  it('streams the moderator list with channel info', async () => {
    watchChannelInfoMock.mockReturnValueOnce(
      (async function* () {
        yield { info: { name: 'general', moderators: ['alice'] } }
        yield {}
      })(),
    )
    const chat = new ChatHandle(buildResourceRef())

    const infos = []
    for await (const info of chat.watchChannelInfo()) infos.push(info)

    expect(infos).toEqual([{ name: 'general', moderators: ['alice'] }, {}])
  })
})
