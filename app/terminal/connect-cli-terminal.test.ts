import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import {
  Client as ResourceClient,
  type ClientResourceRef,
} from '@aptre/bldr-sdk/resource/index.js'

import {
  SessionResourceServiceDefinition,
  SessionResourceServiceServiceName,
} from '@s4wave/sdk/session/session_srpc.pb.js'
import {
  SystemStatusServiceDefinition,
  SystemStatusServiceServiceName,
} from '@s4wave/sdk/status/status_srpc.pb.js'

import {
  accessPluginRoot,
  buildCliSessionReads,
} from './connect-cli-terminal.js'

describe('buildCliSessionReads', () => {
  const core = { accessRootResource: vi.fn() }

  beforeEach(() => core.accessRootResource.mockReset())

  it('serves only the reads the CLI commands make', async () => {
    const lookup = buildCliSessionReads(core as unknown as ResourceClient, 7)
    const served: string[] = []
    const services = [
      [SessionResourceServiceServiceName, SessionResourceServiceDefinition],
      [SystemStatusServiceServiceName, SystemStatusServiceDefinition],
    ] as const
    for (const [name, definition] of services) {
      for (const { name: method } of Object.values(definition.methods)) {
        if (await lookup(name, method)) served.push(method)
      }
    }
    expect(served.sort()).toEqual([
      'GetSessionInfo',
      'WatchLockState',
      'WatchRecoveryStatus',
      'WatchResourcesList',
    ])
    expect(core.accessRootResource).not.toHaveBeenCalled()
  })
})

describe('accessPluginRoot', () => {
  beforeEach(() => vi.useFakeTimers())
  afterEach(() => vi.useRealTimers())

  // silentService never answers a new client, as a plugin does while it loads.
  const silentService = () => ({
    ResourceClient: vi.fn(async function* (
      _request: unknown,
      signal?: AbortSignal,
    ) {
      await new Promise((resolve) =>
        signal?.addEventListener('abort', resolve, { once: true }),
      )
      yield* []
    }),
  })

  it('keeps waiting for a plugin that loads slowly', async () => {
    // Fail one real connection attempt by its timeout, then answer.
    const service = silentService()
    const prompt = new AbortController()
    const slow = new ResourceClient(
      service as unknown as ConstructorParameters<typeof ResourceClient>[0],
      prompt.signal,
    )
    const answer = {} as ClientResourceRef
    const accessRootResource = vi
      .fn<() => Promise<ClientResourceRef>>()
      .mockImplementationOnce(() => slow.accessRootResource())
      .mockResolvedValue(answer)

    const root = accessPluginRoot({ accessRootResource }, prompt.signal)
    await vi.advanceTimersByTimeAsync(31_000)
    expect(await root).toBe(answer)
    expect(service.ResourceClient).toHaveBeenCalled()
    expect(accessRootResource).toHaveBeenCalledTimes(2)
  })

  it('reports any other failure', async () => {
    const accessRootResource = vi.fn().mockRejectedValue(new Error('refused'))
    await expect(
      accessPluginRoot({ accessRootResource }, new AbortController().signal),
    ).rejects.toThrow('refused')
    expect(accessRootResource).toHaveBeenCalledTimes(1)
  })
})
