import { describe, expect, it, vi } from 'vitest'
import { ERR_RPC_ABORT, Packet } from 'starpc'
import { pushable } from 'it-pushable'
import { pipe } from 'it-pipe'
import {
  Client as SRPCClient,
  createHandler,
  createMux,
  type LookupMethod,
  Server,
  StreamConn,
} from 'starpc'
import {
  ResourceServiceClient,
  ResourceServiceDefinition,
} from './resource_srpc.pb.js'
import { handleResourceRpcStream } from './rpc-stream.js'
import { ResourceFailureCode, type ResourceRpcPacket } from './resource.pb.js'

import type {
  ResourceAttachResponse,
  ResourceClientRequest,
  ResourceClientResponse,
} from './resource.pb.js'
import type { ResourceService } from './resource_srpc.pb.js'
import {
  Client,
  ResourceClientError,
  type ClientResourceRef,
} from './client.js'
import { ERR_RESOURCE_RELEASED } from './rpc-stream.js'

function setInitializedResourceSession(client: Client): void {
  Reflect.set(client, 'initState', { clientHandleId: 7, rootResourceId: 1 })
  Reflect.set(client, 'resourceSession', {
    controller: new AbortController(),
    outgoing: { push: vi.fn(), end: vi.fn() },
    generation: 1,
    initialized: true,
    closed: false,
    nextControlId: 0,
    acknowledgedControlId: Number.MAX_SAFE_INTEGER,
    controlWaiters: new Set(),
  })
}

describe('ResourceClient', () => {
  it('abandons a canceled unary call before closing its ResourceRpc route', async () => {
    // Observe the real client request stream while leaving its reply unread.
    const service = buildUnusedService()
    const started = Promise.withResolvers<void>()
    const closed = Promise.withResolvers<void>()
    const packets: ResourceRpcPacket[] = []
    service.ResourceRpc = (requests, signal) => {
      // Consume route controls independently of the response iterator.
      const responses = pushable<ResourceRpcPacket>({ objectMode: true })
      signal?.addEventListener('abort', () => responses.end(), { once: true })
      void (async () => {
        for await (const packet of requests) {
          packets.push(packet)
          if (packet.body?.case === 'init') {
            responses.push({ body: { case: 'ack', value: {} } })
          }
          if (packet.body?.case === 'data') {
            started.resolve()
          }
        }
        closed.resolve()
      })().catch(closed.reject)
      return responses
    }

    // Cancel only the nested unary call while the generation stays live.
    const client = new Client(service, new AbortController().signal)
    setInitializedResourceSession(client)
    const ref = client.createResourceReference(51)
    const controller = new AbortController()
    const result = ref.client.request(
      'test.Root',
      'Spawn',
      new Uint8Array(),
      controller.signal,
    )
    await started.promise
    controller.abort()
    await expect(result).rejects.toThrow(ERR_RPC_ABORT)
    await closed.promise

    // The route carries abandonment after its data and before request EOF.
    expect(packets.at(-1)?.body).toEqual({ case: 'abandon', value: {} })
    expect(
      packets.filter((packet) => packet.body?.case === 'init'),
    ).toHaveLength(1)
    ref.release()
  })

  it('retires an idle transport generation and acquires a fresh root', async () => {
    const service = buildUnusedService()
    const signals: AbortSignal[] = []
    let finished = 0
    service.ResourceClient = async function* (_request, signal) {
      signals.push(signal!)
      try {
        yield buildResourceClientInit(signals.length)
        await new Promise<void>((resolve) => {
          if (signal!.aborted) resolve()
          else
            signal!.addEventListener('abort', () => resolve(), { once: true })
        })
      } finally {
        finished++
      }
    }
    const client = new Client(service, new AbortController().signal)
    const first = await client.accessRootResource()
    const retired = vi.fn()
    client.onConnectionLost(retired)
    const cached = first.client
    const onReleased = vi.fn()
    first.onReleased(onReleased)
    const pendingRoot = client.accessRootResource()

    client.resetConnection()

    expect(first.released).toBe(true)
    expect(signals[0].aborted).toBe(true)
    expect(retired).toHaveBeenCalledOnce()
    const second = await pendingRoot
    expect(second.resourceId).toBe(2)
    expect(second.released).toBe(false)
    expect(client.connectionGeneration).toBe(1)
    await expect(
      cached.request('test.Root', 'Read', new Uint8Array()),
    ).rejects.toThrow('generation')
    expect(onReleased).toHaveBeenCalledExactlyOnceWith('connection-lost')
    expect(first.releaseReason).toBe('connection-lost')
    expect(() => first.createRef(second.resourceId)).toThrow('generation')
    client.dispose('CONNECTION_FAILED')
    await waitForCondition(() => finished === 2)
    client.resetConnection()
    await expect(client.accessRootResource()).rejects.toThrow(
      'Client has been disposed',
    )
  })

  it('rejects pending root acquisition when closed during reconnect', async () => {
    const lost = deferredVoid()
    const controller = new AbortController()
    const service = buildUnusedService()
    service.ResourceClient = async function* (_request, signal) {
      yield buildResourceClientInit(1)
      await Promise.race([
        lost.promise,
        new Promise<void>((resolve) =>
          signal?.addEventListener('abort', () => resolve(), { once: true }),
        ),
      ])
    }
    const client = new Client(service, controller.signal)
    const first = await client.accessRootResource()
    const retired = deferredVoid()
    client.onConnectionLost(retired.resolve)
    lost.resolve()
    await retired.promise
    expect(first.released).toBe(true)
    const pending = client.accessRootResource()
    const rejected = expect(pending).rejects.toThrow(
      'Resource client is closed',
    )
    controller.abort()
    await rejected
  })

  it('clears stale attachSession state on reconnect cleanup', () => {
    const client = new Client(
      buildUnusedService(),
      new AbortController().signal,
    )
    const controller = new AbortController()
    const end = vi.fn()
    const reject = vi.fn()

    Reflect.set(client, 'attachSession', {
      controller,
      outgoing: { end, push: vi.fn() },
      attachIdCtr: 1,
      closed: false,
      muxes: new Map([[1, vi.fn()]]),
      releaseFns: new Map(),
      pending: new Map([[1, { resolve: vi.fn(), reject }]]),
    })

    Reflect.get(client, 'releaseAllResources').call(client, 'connection-lost')

    expect(Reflect.get(client, 'attachSession')).toBe(null)
    expect(controller.signal.aborted).toBe(true)
    expect(end).toHaveBeenCalledOnce()
    expect(reject).toHaveBeenCalledWith(expect.any(Error))
  })

  it('clears stale attachSession state on dispose', () => {
    const client = new Client(
      buildUnusedService(),
      new AbortController().signal,
    )
    const controller = new AbortController()
    const end = vi.fn()

    Reflect.set(client, 'attachSession', {
      controller,
      outgoing: { end, push: vi.fn() },
      attachIdCtr: 1,
      closed: false,
      muxes: new Map(),
      releaseFns: new Map(),
      pending: new Map(),
    })

    client.dispose()

    expect(Reflect.get(client, 'attachSession')).toBe(null)
    expect(controller.signal.aborted).toBe(true)
    expect(end).toHaveBeenCalledOnce()
  })

  it('retries attachResource after attach session closes before addAck', async () => {
    const client = new Client(
      buildUnusedService(),
      new AbortController().signal,
    )
    const first = buildAttachSession()
    const second = buildAttachSession()
    const ensureAttachSession = vi
      .fn()
      .mockImplementationOnce(async () => {
        Reflect.set(client, 'attachSession', first)
        return first
      })
      .mockImplementationOnce(async () => {
        Reflect.set(client, 'attachSession', second)
        return second
      })
    vi.spyOn(
      client as unknown as { ensureAttachSession: () => Promise<unknown> },
      'ensureAttachSession',
    ).mockImplementation(ensureAttachSession)

    first.outgoing.push.mockImplementation(() => {
      queueMicrotask(() => {
        Reflect.set(client, 'attachSession', null)
        const pending = first.pending.get(1)
        first.pending.delete(1)
        pending?.reject(
          new ResourceClientError(
            'Resource attach session closed',
            'ATTACH_SESSION_CLOSED',
          ),
        )
      })
    })
    second.outgoing.push.mockImplementation((pkt) => {
      if (pkt.body?.case === 'add') {
        queueMicrotask(() => {
          const pending = second.pending.get(1)
          second.pending.delete(1)
          pending?.resolve(73)
        })
      }
    })

    const result = await client.attachResource('test-handler', vi.fn())

    expect(result.resourceId).toBe(73)
    expect(ensureAttachSession).toHaveBeenCalledTimes(2)
    expect(second.muxes.get(73)).toBeTypeOf('function')

    result.cleanup()

    expect(second.muxes.has(73)).toBe(false)
    expect(second.outgoing.push).toHaveBeenCalledTimes(2)
    expect(second.outgoing.push).toHaveBeenLastCalledWith({
      body: {
        case: 'detach',
        value: { resourceId: 73 },
      },
    })
  })

  it('attachResourceTree cleanup runs release callback', async () => {
    const client = new Client(
      buildUnusedService(),
      new AbortController().signal,
    )
    const sess = buildAttachSession()
    Reflect.set(client, 'ensureAttachSession', vi.fn().mockResolvedValue(sess))

    sess.outgoing.push.mockImplementation((pkt) => {
      if (pkt.body?.case === 'add') {
        queueMicrotask(() => {
          const pending = sess.pending.get(1)
          sess.pending.delete(1)
          pending?.resolve(73)
        })
      }
    })

    const release = vi.fn()
    const result = await client.attachResourceTree(
      'tree-handler',
      vi.fn(),
      undefined,
      release,
    )

    expect(result.resourceId).toBe(73)
    expect(release).not.toHaveBeenCalled()
    expect(sess.muxes.has(73)).toBe(true)
    expect(sess.releaseFns.has(73)).toBe(true)

    result.cleanup()

    expect(release).toHaveBeenCalledOnce()
    expect(sess.muxes.has(73)).toBe(false)
    expect(sess.releaseFns.has(73)).toBe(false)
  })

  it('ResourceAttach stream close runs release callback', async () => {
    const closeAttach = deferredVoid()
    const service = buildUnusedService()
    service.ResourceAttach = async function* (request) {
      const incoming = request[Symbol.asyncIterator]()

      const init = await incoming.next()
      expect(init.done).toBe(false)
      expect(init.value?.body).toEqual({
        case: 'init',
        value: { clientHandleId: 7 },
      })
      const ack: ResourceAttachResponse = {
        body: {
          case: 'ack',
          value: {},
        },
      }
      yield ack

      const add = await incoming.next()
      expect(add.done).toBe(false)
      expect(add.value?.body).toEqual({
        case: 'add',
        value: { attachId: 1, label: 'tree-handler' },
      })
      const addAck: ResourceAttachResponse = {
        body: {
          case: 'addAck',
          value: { attachId: 1, resourceId: 73 },
        },
      }
      yield addAck

      await closeAttach.promise
    }

    const client = new Client(service, new AbortController().signal)
    setInitializedResourceSession(client)

    const release = vi.fn()
    await client.attachResourceTree('tree-handler', vi.fn(), undefined, release)
    const sess = Reflect.get(client, 'attachSession')

    expect(sess).toBeTruthy()
    expect(release).not.toHaveBeenCalled()
    expect(Reflect.get(sess, 'muxes').has(73)).toBe(true)
    expect(Reflect.get(sess, 'releaseFns').has(73)).toBe(true)

    closeAttach.resolve()

    await waitForCondition(() => release.mock.calls.length === 1)
    await waitForCondition(() => Reflect.get(client, 'attachSession') === null)

    Reflect.get(client, 'clearAttachSession').call(client, sess)
    expect(release).toHaveBeenCalledOnce()
    expect(Reflect.get(sess, 'muxes').has(73)).toBe(false)
    expect(Reflect.get(sess, 'releaseFns').has(73)).toBe(false)
    expect(Reflect.get(sess, 'controller').signal.aborted).toBe(true)
    expect(Reflect.get(sess, 'closed')).toBe(true)
  })

  it('invalidates cached resources when attach reports a missing client', async () => {
    const service = buildUnusedService()
    service.ResourceAttach = async function* (request) {
      await request[Symbol.asyncIterator]().next()
      yield {
        body: {
          case: 'ack' as const,
          value: {
            failure: {
              code: ResourceFailureCode.CLIENT_RELEASED,
              message: 'generation gone',
            },
          },
        },
      }
    }

    const client = new Client(service, new AbortController().signal)
    const onConnectionLost = vi.fn()
    client.onConnectionLost(onConnectionLost)
    const connectionController = new AbortController()
    setInitializedResourceSession(client)
    Reflect.set(client, 'connectionController', connectionController)
    const ref = client.createResourceReference(1)

    await expect(
      client.attachResource('test-handler', vi.fn()),
    ).rejects.toEqual(
      expect.objectContaining({
        code: 'CONNECTION_FAILED',
        cause: expect.objectContaining({
          failure: expect.objectContaining({
            code: ResourceFailureCode.CLIENT_RELEASED,
          }),
        }),
      }),
    )

    expect(ref.released).toBe(true)
    expect(client.connectionGeneration).toBe(1)
    expect(onConnectionLost).toHaveBeenCalledOnce()
    expect(connectionController.signal.aborted).toBe(true)
    expect(Reflect.get(client, 'connectionController')).toBe(null)
    expect(Reflect.get(client, 'initState')).toBe(null)
    expect(Reflect.get(client, 'initPromise')).toBe(null)
  })

  it('waits for prior lifecycle controls before opening ResourceRpc', async () => {
    const service = buildUnusedService()
    const controller = new AbortController()
    let allowAck: (() => void) | undefined
    const ackAllowed = new Promise<void>((resolve) => {
      allowAck = resolve
    })
    let controlSeen: (() => void) | undefined
    const sawControl = new Promise<void>((resolve) => {
      controlSeen = resolve
    })
    const rpcError = new Error('ResourceRpc started')
    const resourceRpc = vi.fn(() => {
      throw rpcError
    })
    service.ResourceRpc = resourceRpc
    service.ResourceClient = async function* (request, abortSignal) {
      const incoming = request[Symbol.asyncIterator]()
      const init = await incoming.next()
      expect(init.value?.body?.case).toBe('init')
      yield {
        body: {
          case: 'init' as const,
          value: { clientHandleId: 7, rootResourceId: 1 },
        },
      }
      const control = await incoming.next()
      expect(control.value?.body?.case).toBe('adopt')
      controlSeen?.()
      await ackAllowed
      yield {
        body: {
          case: 'controlAck' as const,
          value: { controlId: control.value?.controlId ?? 0 },
        },
      }
      await new Promise<void>((resolve) => {
        abortSignal?.addEventListener('abort', () => resolve(), { once: true })
      })
    }

    const client = new Client(service, controller.signal)
    const root = await client.accessRootResource()
    const callController = new AbortController()
    const canceledCall = root.client.request(
      'test.Service',
      'Call',
      new Uint8Array(),
      callController.signal,
    )
    await sawControl
    expect(resourceRpc).not.toHaveBeenCalled()
    callController.abort()
    await expect(canceledCall).rejects.toThrow(ERR_RPC_ABORT)
    expect(resourceRpc).not.toHaveBeenCalled()

    const call = root.client.request('test.Service', 'Call', new Uint8Array())
    allowAck?.()
    await expect(call).rejects.toBe(rpcError)
    expect(resourceRpc).toHaveBeenCalledOnce()
    controller.abort()
  })

  it('delivers ResourceRpc call data after stream ack', async () => {
    const service = buildUnusedService()
    let resourceRpcCalls = 0
    service.ResourceRpc = async function* (request) {
      resourceRpcCalls++
      const incoming = request[Symbol.asyncIterator]()
      const initPacket = await readResourceRpcPacket(incoming)

      expect(initPacket.body).toEqual({
        case: 'init',
        value: { resourceId: 51 },
      })

      yield {
        body: {
          case: 'ack' as const,
          value: {},
        },
      }

      const dataPacket = await readResourceRpcPacket(incoming)
      expect(dataPacket.body?.case).toBe('data')
      if (dataPacket.body?.case !== 'data') {
        throw new Error('expected ResourceRpc data packet')
      }

      const callStart = Packet.fromBinary(dataPacket.body.value)
      expect(callStart.body?.case).toBe('callStart')
      if (callStart.body?.case !== 'callStart') {
        throw new Error('expected nested SRPC call start')
      }
      expect(callStart.body.value.rpcService).toBe(
        's4wave.space.SpaceResourceService',
      )
      expect(callStart.body.value.rpcMethod).toBe('MountSpaceContents')
      expect(callStart.body.value.data?.length ?? 0).toBe(0)
      expect(callStart.body.value.dataIsZero).toBe(true)

      yield {
        body: {
          case: 'data' as const,
          value: Packet.toBinary({
            body: {
              case: 'callData',
              value: {
                data: new Uint8Array([7]),
                complete: true,
              },
            },
          }),
        },
      }
    }

    const client = new Client(service, new AbortController().signal)
    setInitializedResourceSession(client)

    const result = await client
      .createResourceReference(51)
      .client.request(
        's4wave.space.SpaceResourceService',
        'MountSpaceContents',
        new Uint8Array(0),
      )

    expect([...result]).toEqual([7])
    expect(resourceRpcCalls).toBe(1)
  })

  it('marks stale ResourceRpc refs route-refused before ack error rejects the request', async () => {
    const service = buildUnusedService()
    const staleMessage = 'selected handle is no longer available'
    service.ResourceRpc = async function* (request) {
      const incoming = request[Symbol.asyncIterator]()
      const initPacket = await readResourceRpcPacket(incoming)

      expect(initPacket.body).toEqual({
        case: 'init',
        value: { resourceId: 51 },
      })

      yield {
        body: {
          case: 'ack' as const,
          value: {
            failure: {
              code: ResourceFailureCode.RESOURCE_OR_CLIENT_RELEASED,
              message: staleMessage,
            },
          },
        },
      }

      throw new Error(staleMessage)
    }

    const client = new Client(service, new AbortController().signal)
    setInitializedResourceSession(client)
    const onResourceReleased = vi.fn()
    client.onResourceReleased(onResourceReleased)
    const ref = client.createResourceReference(51)

    await expect(
      ref.client
        .request(
          's4wave.space.SpaceResourceService',
          'MountSpaceContents',
          new Uint8Array(0),
        )
        .catch((error: unknown) => {
          expect(ref.released).toBe(true)
          expect(onResourceReleased).toHaveBeenCalledOnce()
          expect(onResourceReleased).toHaveBeenCalledWith({
            resourceId: 51,
            reason: 'route-refused',
          })
          throw error
        }),
    ).rejects.toThrow(staleMessage)

    expect(onResourceReleased).toHaveBeenCalledOnce()
  })

  it.each([
    {
      name: 'resource not found',
      message: 'resource not found: resource 51',
    },
    {
      name: 'invalid resource id',
      message: 'invalid resource id: 51',
    },
  ])(
    'keeps valid ResourceRpc refs alive on untyped $name errors',
    async ({ message }) => {
      const service = buildUnusedService()
      const openError = new Error(message)
      service.ResourceRpc = () => {
        throw openError
      }

      const client = new Client(service, new AbortController().signal)
      setInitializedResourceSession(client)
      const onResourceReleased = vi.fn()
      client.onResourceReleased(onResourceReleased)
      const ref = client.createResourceReference(51)

      await expect(
        ref.client.request(
          's4wave.space.SpaceResourceService',
          'MountSpaceContents',
          new Uint8Array(0),
        ),
      ).rejects.toBe(openError)

      expect(ref.released).toBe(false)
      expect(onResourceReleased).not.toHaveBeenCalled()
    },
  )

  it.each([
    'client was released',
    'resource not found',
    'invalid resource id',
    'resource or client was released',
  ])(
    'keeps ResourceRpc refs alive when a handler fails with %j',
    async (message) => {
      const service = buildUnusedService()
      let calls = 0
      service.ResourceRpc = async function* (request) {
        const incoming = request[Symbol.asyncIterator]()
        await readResourceRpcPacket(incoming)
        yield { body: { case: 'ack' as const, value: {} } }
        await readResourceRpcPacket(incoming)

        const callData =
          calls++ === 0
            ? { error: message, complete: true }
            : { data: new Uint8Array([7]), complete: true }
        yield {
          body: {
            case: 'data' as const,
            value: Packet.toBinary({
              body: { case: 'callData', value: callData },
            }),
          },
        }
      }

      const client = new Client(service, new AbortController().signal)
      setInitializedResourceSession(client)
      const onResourceReleased = vi.fn()
      client.onResourceReleased(onResourceReleased)
      const ref = client.createResourceReference(51)
      const request = () =>
        ref.client.request(
          's4wave.space.SpaceResourceService',
          'MountSpaceContents',
          new Uint8Array(0),
        )

      await expect(request()).rejects.toThrow(message)
      expect(ref.released).toBe(false)
      expect(onResourceReleased).not.toHaveBeenCalled()
      expect([...(await request())]).toEqual([7])
    },
  )

  it('retires a ref server-released before a released call error reaches the caller', async () => {
    const service = buildUnusedService()
    service.ResourceRpc = async function* (request) {
      const incoming = request[Symbol.asyncIterator]()
      await readResourceRpcPacket(incoming)
      yield { body: { case: 'ack' as const, value: {} } }
      await readResourceRpcPacket(incoming)
      yield {
        body: {
          case: 'data' as const,
          value: Packet.toBinary({
            body: {
              case: 'callData',
              value: { error: ERR_RESOURCE_RELEASED, complete: true },
            },
          }),
        },
      }
    }

    const client = new Client(service, new AbortController().signal)
    setInitializedResourceSession(client)
    const onResourceReleased = vi.fn()
    client.onResourceReleased(onResourceReleased)
    const ref = client.createResourceReference(51)

    await expect(
      ref.client
        .request(
          's4wave.space.SpaceResourceService',
          'MountSpaceContents',
          new Uint8Array(0),
        )
        .catch((error: unknown) => {
          expect(ref.releaseReason).toBe('server-released')
          throw error
        }),
    ).rejects.toThrow(ERR_RESOURCE_RELEASED)
    expect(onResourceReleased).toHaveBeenCalledWith({
      resourceId: 51,
      reason: 'server-released',
    })
  })

  it('recognizes ResourceClientError from another bundle by its brand', () => {
    const foreign = Object.assign(new Error('closed'), {
      [Symbol.for('bldr.ResourceClientError')]: true,
      code: 'CLIENT_DISPOSED',
    })

    expect(foreign instanceof ResourceClientError).toBe(true)
    expect(new Error('closed') instanceof ResourceClientError).toBe(false)
    expect(
      new ResourceClientError('closed', 'CLIENT_DISPOSED') instanceof
        ResourceClientError,
    ).toBe(true)
  })

  it('queues one adopt and one final release in FIFO order', async () => {
    const controls: ResourceClientRequest[] = []
    const service = buildUnusedService()
    service.ResourceClient = async function* (request) {
      let initialized = false
      for await (const control of request) {
        controls.push(control)
        if (!initialized) {
          initialized = true
          yield buildResourceClientInit(1)
        }
      }
    }

    const client = new Client(service, new AbortController().signal)
    const first = await client.accessRootResource()
    await waitForCondition(() => controls.length === 2)
    const second = first.createRef(first.resourceId)
    await new Promise((resolve) => setTimeout(resolve, 0))
    const reportError = vi.spyOn(console, 'error').mockImplementation(() => {})
    const observer = vi.fn(() => {
      throw new Error('subscriber failed')
    })
    first.onReleased(observer)
    first.release()
    expect(observer).toHaveBeenCalledExactlyOnceWith('client-released')
    expect(reportError).toHaveBeenCalledOnce()
    reportError.mockRestore()
    await new Promise((resolve) => setTimeout(resolve, 0))
    expect(controls).toHaveLength(2)

    second.release()
    await waitForCondition(() => controls.length === 3)
    expect(
      controls.map((control) => [
        control.body?.case,
        control.body?.case === 'adopt' || control.body?.case === 'release'
          ? control.body.value.resourceId
          : undefined,
      ]),
    ).toEqual([
      ['init', undefined],
      ['adopt', 1],
      ['release', 1],
    ])

    // Failed construction relinquishes the newly adopted child, even after parent retirement.
    class BrokenResource {
      constructor(_ref: ClientResourceRef) {
        throw new Error('wrapper failed')
      }
    }
    expect(() => first.createResource(12, BrokenResource)).toThrow(
      'wrapper failed',
    )
    await waitForCondition(() => controls.length === 5)
    expect(controls.slice(3).map((control) => control.body?.case)).toEqual([
      'adopt',
      'release',
    ])

    client.dispose()
  })

  it('drains final releases before a normal ResourceClient close', async () => {
    const controls: ResourceClientRequest[] = []
    const streamDone = Promise.withResolvers<void>()
    const service = buildUnusedService()
    service.ResourceClient = async function* (request, signal) {
      try {
        let initialized = false
        for await (const control of request) {
          controls.push(control)
          if (!initialized) {
            initialized = true
            yield buildResourceClientInit(1)
          }
          if (control.body?.case === 'release') {
            expect(signal?.aborted).toBe(false)
          }
        }
      } finally {
        streamDone.resolve()
      }
    }

    const client = new Client(service, new AbortController().signal)
    await client.accessRootResource()
    await waitForCondition(() => controls.length === 2)

    client.dispose()
    await streamDone.promise

    expect(
      controls.map((control) => [
        control.body?.case,
        control.body?.case === 'adopt' || control.body?.case === 'release'
          ? control.body.value.resourceId
          : undefined,
      ]),
    ).toEqual([
      ['init', undefined],
      ['adopt', 1],
      ['release', 1],
    ])
  })

  it('retries ResourceClient streams that close after init', async () => {
    vi.useFakeTimers()
    const service = buildUnusedService()
    const firstStream = { close: null as (() => void) | null }
    let calls = 0
    service.ResourceClient = vi.fn(async function* (_request, signal) {
      calls++
      if (calls === 1) {
        yield {
          body: {
            case: 'init' as const,
            value: { clientHandleId: 7, rootResourceId: 1 },
          },
        }
        await new Promise<void>((resolve) => {
          firstStream.close = resolve
          signal?.addEventListener('abort', resolve, { once: true })
        })
        return
      }
      yield {
        body: {
          case: 'init' as const,
          value: { clientHandleId: 8, rootResourceId: 2 },
        },
      }
      await new Promise<void>((resolve) => {
        signal?.addEventListener('abort', resolve, { once: true })
      })
    })

    const client = new Client(service, new AbortController().signal)
    const generations: number[] = []
    client.onConnectionLost(() => generations.push(client.connectionGeneration))
    const first = await client.accessRootResource()

    expect(first.resourceId).toBe(1)
    expect(client.connectionGeneration).toBe(0)

    if (!firstStream.close) {
      throw new Error('expected first ResourceClient stream close callback')
    }
    firstStream.close()
    await vi.advanceTimersByTimeAsync(0)

    expect(first.released).toBe(true)
    expect(generations).toEqual([1])
    expect(Reflect.get(client, 'initState')).toBe(null)
    expect(Reflect.get(client, 'initPromise')).toBeInstanceOf(Promise)

    const secondPromise = client.accessRootResource()
    await vi.advanceTimersByTimeAsync(500)
    const second = await secondPromise

    expect(second.resourceId).toBe(2)
    expect(client.connectionGeneration).toBe(1)
    expect(calls).toBe(2)

    client.dispose()
    vi.useRealTimers()
  })

  it('retries ResourceClient stream resets without warning spam', async () => {
    vi.useFakeTimers()
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    const service = buildUnusedService()
    const calls = { count: 0 }
    service.ResourceClient = vi.fn(async function* (_request, signal) {
      calls.count++
      yield buildResourceClientInit(calls.count)
      await new Promise<void>((resolve) => {
        setTimeout(resolve, 1)
        signal?.addEventListener('abort', resolve, { once: true })
      })
      if (!signal?.aborted && calls.count === 1) {
        throw { name: 'StreamResetError', message: 'stream reset' }
      }
      await new Promise<void>((resolve) => {
        signal?.addEventListener('abort', resolve, { once: true })
      })
    })

    try {
      const client = new Client(service, new AbortController().signal)
      const first = await client.accessRootResource()

      expect(first.resourceId).toBe(1)

      await vi.advanceTimersByTimeAsync(501)

      const second = await client.accessRootResource()

      expect(second.resourceId).toBe(2)
      expect(calls.count).toBe(2)
      expect(warn).not.toHaveBeenCalled()

      client.dispose()
    } finally {
      warn.mockRestore()
      vi.useRealTimers()
    }
  })

  it('retries stringified ResourceClient stream resets without warning spam', async () => {
    vi.useFakeTimers()
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
    const service = buildUnusedService()
    const calls = { count: 0 }
    service.ResourceClient = vi.fn(async function* (_request, signal) {
      calls.count++
      yield buildResourceClientInit(calls.count)
      await new Promise<void>((resolve) => {
        setTimeout(resolve, 1)
        signal?.addEventListener('abort', resolve, { once: true })
      })
      if (!signal?.aborted && calls.count === 1) {
        throw { toString: () => 'StreamResetError: stream reset' }
      }
      await new Promise<void>((resolve) => {
        signal?.addEventListener('abort', resolve, { once: true })
      })
    })

    try {
      const client = new Client(service, new AbortController().signal)
      const first = await client.accessRootResource()

      expect(first.resourceId).toBe(1)

      await vi.advanceTimersByTimeAsync(501)

      const second = await client.accessRootResource()

      expect(second.resourceId).toBe(2)
      expect(calls.count).toBe(2)
      expect(warn).not.toHaveBeenCalled()

      client.dispose()
    } finally {
      warn.mockRestore()
      vi.useRealTimers()
    }
  })

  it('reports a pre-init stream failure and connects on explicit retry', async () => {
    const service = buildUnusedService()
    let calls = 0
    service.ResourceClient = vi.fn(async function* (_request, signal) {
      calls++
      if (calls === 1) {
        throw new Error('local transport unavailable')
      }
      yield {
        body: {
          case: 'init' as const,
          value: { clientHandleId: 8, rootResourceId: 2 },
        },
      }
      await new Promise<void>((resolve) => {
        signal?.addEventListener('abort', resolve, { once: true })
      })
    })

    const client = new Client(service, new AbortController().signal)
    await expect(client.accessRootResource()).rejects.toMatchObject({
      code: 'CONNECTION_FAILED',
      message:
        'Failed to initialize client connection: local transport unavailable',
      cause: new Error('local transport unavailable'),
    })
    expect(calls).toBe(1)

    const root = await client.accessRootResource()

    expect(root.resourceId).toBe(2)
    expect(calls).toBe(2)

    client.dispose()
  })

  it('reports an initialization timeout and connects on explicit retry', async () => {
    vi.useFakeTimers()
    const service = buildUnusedService()
    let calls = 0
    service.ResourceClient = vi.fn(async function* (_request, signal) {
      calls++
      if (calls === 1) {
        await new Promise<void>((resolve) => {
          signal?.addEventListener('abort', resolve, { once: true })
        })
        return
      }
      yield {
        body: {
          case: 'init' as const,
          value: { clientHandleId: 8, rootResourceId: 2 },
        },
      }
      await new Promise<void>((resolve) => {
        signal?.addEventListener('abort', resolve, { once: true })
      })
    })

    const client = new Client(service, new AbortController().signal)
    const failure = expect(client.accessRootResource()).rejects.toThrow(
      'ResourceClient stream did not initialize before timeout',
    )

    await vi.advanceTimersByTimeAsync(30000)
    await failure
    expect(calls).toBe(1)

    const root = await client.accessRootResource()

    expect(root.resourceId).toBe(2)
    expect(calls).toBe(2)

    client.dispose()
    vi.useRealTimers()
  })

  it('closes ResourceRpc Yamux streams after serverStreamingRequest completes, fails, or breaks early', async () => {
    // Wire a real Yamux StreamConn pair serving ResourceService with HandleResourceRpc semantics.
    const innerLookup: LookupMethod = async (svc, meth) => {
      if (svc === 'test.Svc' && meth === 'FiniteStream') {
        return async (src, sink) => {
          for await (const _ of src) break
          await sink(
            (async function* () {
              yield new Uint8Array([1])
              yield new Uint8Array([2])
            })(),
          )
        }
      }
      if (svc === 'test.Svc' && meth === 'InfiniteStream') {
        return async (src, sink, ctx) => {
          for await (const _ of src) break
          await sink(
            (async function* () {
              yield new Uint8Array([9])
              await new Promise<void>((resolve) => {
                ctx?.signal?.addEventListener('abort', () => resolve(), {
                  once: true,
                })
              })
            })(),
          )
        }
      }
      if (svc === 'test.Svc' && meth === 'FailClientStream') {
        return async () => {
          throw new Error('client stream failed')
        }
      }
      return null
    }

    const resMux = createMux()
    resMux.register(
      createHandler(ResourceServiceDefinition, {
        ResourceClient: async function* (req, signal) {
          yield buildResourceClientInit(1)
          const controls = pushable<ResourceClientResponse>({
            objectMode: true,
          })
          signal?.addEventListener('abort', () => controls.end(), {
            once: true,
          })
          void (async () => {
            try {
              for await (const msg of req) {
                if (
                  msg.body?.case === 'adopt' ||
                  msg.body?.case === 'release'
                ) {
                  controls.push({
                    body: {
                      case: 'controlAck',
                      value: { controlId: msg.controlId ?? 0 },
                    },
                  })
                }
              }
            } finally {
              controls.end()
            }
          })()
          yield* controls
        },
        ResourceAttach: async function* () {},
        ResourceRpc: (req, signal) =>
          handleResourceRpcStream(
            req[Symbol.asyncIterator](),
            async () => new Server(innerLookup).rpcStreamHandler,
            signal,
          ),
      }),
    )

    const serverConn = new StreamConn(new Server(resMux.lookupMethod), {
      direction: 'inbound',
    })
    const clientConn = new StreamConn(undefined, { direction: 'outbound' })
    void pipe(clientConn, serverConn, clientConn)

    const svc = new ResourceServiceClient(
      new SRPCClient(clientConn.buildOpenStreamFunc()),
    )
    const client = new Client(svc, new AbortController().signal)
    const root = await client.accessRootResource()
    const baseStreams = clientConn.streams.length

    try {
      // Completed server-streaming calls must close their Yamux streams.
      for (let i = 0; i < 15; i++) {
        const items: number[] = []
        for await (const chunk of root.client.serverStreamingRequest(
          'test.Svc',
          'FiniteStream',
          new Uint8Array([1]),
        )) {
          items.push(chunk[0]!)
        }
        expect(items).toEqual([1, 2])
      }

      // Breaking out of a server-streaming call without AbortSignal must cancel its route.
      for await (const chunk of root.client.serverStreamingRequest(
        'test.Svc',
        'InfiniteStream',
        new Uint8Array([1]),
      )) {
        expect(chunk[0]).toBe(9)
        break
      }

      // Breaking out of a bidirectional stream without AbortSignal must cancel its route.
      const bidiTx = pushable<Uint8Array>({ objectMode: true })
      bidiTx.push(new Uint8Array([1]))
      for await (const chunk of root.client.bidirectionalStreamingRequest(
        'test.Svc',
        'InfiniteStream',
        bidiTx,
      )) {
        expect(chunk[0]).toBe(9)
        break
      }

      // A failing client-streaming call must also close its route.
      const clientTx = pushable<Uint8Array>({ objectMode: true })
      clientTx.push(new Uint8Array([1]))
      clientTx.end()
      await expect(
        root.client.clientStreamingRequest(
          'test.Svc',
          'FailClientStream',
          clientTx,
        ),
      ).rejects.toThrow('client stream failed')

      await waitForCondition(() => clientConn.streams.length === baseStreams)
      expect(clientConn.streams.length).toBe(baseStreams)
    } finally {
      client.dispose()
      clientConn.close()
      serverConn.close()
    }
  })
})

function buildUnusedService(): ResourceService {
  return {
    ResourceClient() {
      throw new Error('unused')
    },
    ResourceRpc() {
      throw new Error('unused')
    },
    ResourceAttach() {
      throw new Error('unused')
    },
  }
}

function buildResourceClientInit(resourceId: number): ResourceClientResponse {
  return {
    body: {
      case: 'init',
      value: { clientHandleId: resourceId, rootResourceId: resourceId },
    },
  }
}

async function readResourceRpcPacket(
  incoming: AsyncIterator<ResourceRpcPacket>,
): Promise<ResourceRpcPacket> {
  const next = await Promise.race([
    incoming.next(),
    new Promise<IteratorResult<ResourceRpcPacket>>((_, reject) => {
      setTimeout(() => reject(new Error('timed out waiting for packet')), 1000)
    }),
  ])
  if (next.done) {
    throw new Error('ResourceRpc stream closed before packet')
  }
  return next.value
}

async function waitForCondition(condition: () => boolean): Promise<void> {
  const deadline = Date.now() + 1000
  while (Date.now() < deadline) {
    if (condition()) {
      return
    }
    await new Promise((resolve) => setTimeout(resolve, 5))
  }
  throw new Error('timed out waiting for condition')
}

function deferredVoid(): { promise: Promise<void>; resolve: () => void } {
  const holder: { resolve?: () => void } = {}
  const promise = new Promise<void>((resolve) => {
    holder.resolve = resolve
  })
  return {
    promise,
    resolve() {
      holder.resolve?.()
    },
  }
}

function buildAttachSession() {
  return {
    controller: new AbortController(),
    outgoing: { end: vi.fn(), push: vi.fn() },
    attachIdCtr: 0,
    closed: false,
    muxes: new Map<number, unknown>(),
    pending: new Map<
      number,
      { resolve: (resourceId: number) => void; reject: (err: Error) => void }
    >(),
    releaseFns: new Map<number, () => void>(),
  }
}
