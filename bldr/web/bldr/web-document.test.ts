import { afterEach, describe, expect, it, vi } from 'vitest'

import type {
  ConnectWebRuntimeAck,
  WebDocumentToClient,
} from '../runtime/runtime.js'
import {
  WebWorkerGenerationState,
  WebWorkerMode,
} from '../document/document.pb.js'
import {
  WebRuntimeClientInit,
  WebRuntimeClientType,
} from '../runtime/runtime.pb.js'
import {
  WebDocument,
  registerUpdatedServiceWorker,
  shouldForceDedicatedWorkers,
} from './web-document.js'
import {
  type RuntimeClientStreamOpenGateResult,
  WebRuntimeClient,
} from './web-runtime-client.js'
import { SabPairBroker } from './sab-pair-broker.js'
import { resetStartupMarksForTest, startupMarkPrefix } from './startup-marks.js'

type TestWorkbox = {
  register(): Promise<ServiceWorkerRegistration>
  update(): Promise<void>
  controlling: Promise<ServiceWorker>
}

type TestWebDocument = {
  closed?: true | Error
  hidden: boolean
  resumeReady: boolean
  resumeReadyPending: boolean
  resumeReadySequence: number
  swMessageListenerAttached: boolean
  runtimeConnected: boolean
  serviceWorkerPort?: MessagePort
  webViews: Record<string, unknown>
  webWorkers: Record<string, Record<string, unknown> & { port: MessagePort }>
  pluginSingletonReady: Promise<void>
  pluginSingletonLockEnabled: boolean
  pluginSingletonAcquired: boolean
  singletonAbort?: AbortController
  dedicatedRuntimeHost?: {
    role: string
    connectedHostDocumentId?: string
    connectedHostGeneration?: string
    openClientChannel?: (init: WebRuntimeClientInit) => Promise<MessagePort>
  }
  sabPairBroker: SabPairBroker
  webrtcBridgeEndpoints: Map<string, unknown>
  opfsWorkers: Map<string, { terminate: ReturnType<typeof vi.fn> }>
  firstWorkerReadyMarked: boolean
  notifyWebWorkerUpdated: ReturnType<typeof vi.fn>
  webStatusStream: {
    pushChangeEvent: ReturnType<typeof vi.fn>
    snapshot: Promise<null>
  }
  scheduleResumeReadySeed(): void
  onVisibilityChange(hidden: boolean): void
  webDocumentUuid: string
  onWebWorkerMessage(workerID: string, event: MessageEvent): void
  onWebDocumentClientMessage(event: MessageEvent): void
  initServiceWorker(
    wb: TestWorkbox,
    swUrl: string,
    onControlReady?: () => void,
  ): Promise<void>
  startRuntimeOnce?: () => void
  onRuntimeOpfsBrokerMessage(brokerPort: MessagePort, event: MessageEvent): void
  refreshPluginSingletonLock(): void
  releasePluginSingletonLock(): void
  buildWebDocumentStatusSnapshot(): Promise<unknown>
  openWebDocumentHostStream(): Promise<unknown>
  openWebRuntimeClient(init: WebRuntimeClientInit): Promise<MessagePort>
  handleClientConnectWebRuntime(
    from: string,
    init: Uint8Array,
    port: MessagePort,
  ): Promise<void>
  handleRuntimeFailed(reason: string): void
  removeWebWorker(request: {
    id: string
    generation?: string
  }): Promise<unknown>
  taskEnsureWebRuntimeConn(): void
  initServiceWorkerPort(sw: { postMessage: (msg: unknown) => void }): void
  startWebRuntimeConnection(): void
  webDocumentLivenessLockState?: 'idle' | 'pending' | 'held'
  webRuntimeClient: {
    openStream: () => Promise<unknown>
    waitConn?: () => Promise<unknown>
    rerouteChannel?: (opts?: {
      reconnect?: boolean
      runtimeLost?: boolean
    }) => Promise<void>
  }
  sharedWorkerPath: string
  opfsWorkerPath: string
  forceDedicatedWorkers: boolean
  firstWorkerCreationMarked: boolean
  workerCommsDetect: Promise<{
    config: 'A' | 'B' | 'C' | 'F'
    caps: Record<string, boolean>
  }>
  crossTabManager: {
    handleMessage(data: unknown, ports: readonly MessagePort[]): boolean
    close(): void
  }
}

function buildTestWebDocument(hidden = false): TestWebDocument {
  const doc = Object.create(WebDocument.prototype) as TestWebDocument
  Object.assign(doc, {
    webDocumentUuid: 'document-1',
    webRuntimeId: 'runtime-1',
    closed: undefined,
    hidden,
    resumeReady: false,
    resumeReadyPending: false,
    resumeReadySequence: 0,
    runtimeConnected: true,
    swMessageListenerAttached: false,
    webDocumentLivenessLockState: 'held',
    webRuntimeClient: {
      openStream: vi.fn(),
      waitConn: vi.fn().mockResolvedValue(undefined),
    },
    serviceWorkerPort: undefined,
    webViews: {},
    webWorkers: {},
    workerCreates: new Map(),
    pluginSingletonReady: Promise.resolve(),
    pluginSingletonLockEnabled: false,
    pluginSingletonAcquired: false,
    singletonAbort: undefined,
    sabPairBroker: new SabPairBroker(),
    webrtcBridgeEndpoints: new Map(),
    opfsWorkers: new Map(),
    firstWorkerReadyMarked: false,
    notifyWebWorkerUpdated: vi.fn(),
    webStatusStream: {
      pushChangeEvent: vi.fn(),
      snapshot: Promise.resolve(null),
    },
    eventHandlers: {},
    sharedWorkerPath: '/shw.mjs',
    opfsWorkerPath: '/opfs-worker.mjs',
    forceDedicatedWorkers: true,
    firstWorkerCreationMarked: false,
    workerCommsDetect: Promise.resolve({
      config: 'B',
      caps: {
        crossOriginIsolated: true,
        sabAvailable: true,
        opfsAvailable: false,
        webLocksAvailable: true,
        broadcastChannelAvailable: true,
      },
    }),
    crossTabManager: {
      handleMessage: vi.fn().mockReturnValue(false),
      close: vi.fn(),
    },
  })
  return doc
}

function installFakeMessageChannel(): {
  channels: Array<{ port1: MessagePort; port2: MessagePort }>
  port(): MessagePort
} {
  const channels: Array<{ port1: MessagePort; port2: MessagePort }> = []
  class FakeMessagePort {
    public onmessage: ((ev: MessageEvent) => void) | null = null
    public postMessage = vi.fn()
    public start = vi.fn()
    public close = vi.fn()
  }
  class FakeMessageChannel {
    public readonly port1 = new FakeMessagePort() as unknown as MessagePort
    public readonly port2 = new FakeMessagePort() as unknown as MessagePort

    public constructor() {
      channels.push({ port1: this.port1, port2: this.port2 })
    }
  }
  vi.stubGlobal('MessagePort', FakeMessagePort)
  vi.stubGlobal('MessageChannel', FakeMessageChannel)
  return {
    channels,
    port() {
      return new FakeMessagePort() as unknown as MessagePort
    },
  }
}

function buildTestWorker(port: MessagePort = {} as MessagePort): Record<
  string,
  unknown
> & {
  port: MessagePort
  isShared: boolean
  ready: boolean
  plugin: boolean
  generationState: WebWorkerGenerationState
  generation: string
  failureReason?: string
  setGenerationState(
    generationState: WebWorkerGenerationState,
    failureReason?: string,
  ): void
  close: ReturnType<typeof vi.fn>
} {
  return {
    port,
    isShared: false,
    ready: false,
    plugin: true,
    generationState: WebWorkerGenerationState.STARTUP_RUNNING,
    generation: '',
    setGenerationState(
      generationState: WebWorkerGenerationState,
      failureReason?: string,
    ) {
      this.generationState = generationState
      if (failureReason) {
        this.failureReason = failureReason
      }
    },
    close: vi.fn().mockResolvedValue(undefined),
  }
}

function installFakeDedicatedWorker() {
  const workers: Array<{
    url: string
    messages: unknown[]
    terminate: ReturnType<typeof vi.fn>
    postMessage: ReturnType<typeof vi.fn>
    dispatchEvent: (event: Event) => boolean
  }> = []

  class FakeWorker {
    private readonly eventTarget = new EventTarget()
    public onerror: ((ev: ErrorEvent) => void) | null = null
    public readonly messages: unknown[] = []
    public readonly terminate = vi.fn()
    public readonly postMessage = vi.fn((message: unknown) => {
      this.messages.push(message)
    })
    public addEventListener(
      ...args: Parameters<EventTarget['addEventListener']>
    ) {
      this.eventTarget.addEventListener(...args)
    }

    public removeEventListener(
      ...args: Parameters<EventTarget['removeEventListener']>
    ) {
      this.eventTarget.removeEventListener(...args)
    }

    public dispatchEvent(event: Event): boolean {
      return this.eventTarget.dispatchEvent(event)
    }

    constructor(
      public readonly url: string,
      _opts?: WorkerOptions,
    ) {
      workers.push(this)
    }
  }

  vi.stubGlobal('Worker', FakeWorker)
  vi.stubGlobal('SharedWorker', undefined)
  return workers
}

function installFakeSharedWorker() {
  class FakeSharedWorker {
    public onerror: ((ev: Event) => void) | null = null
    public readonly port = {
      postMessage: vi.fn(),
      start: vi.fn(),
    }

    public constructor(
      public readonly url: string,
      public readonly options?: WorkerOptions & { name?: string },
    ) {
      sharedWorkers.push(this)
    }
  }

  const sharedWorkers: FakeSharedWorker[] = []
  vi.stubGlobal('SharedWorker', FakeSharedWorker)
  return sharedWorkers
}

function installSessionStorage(seed?: Record<string, string>): Storage {
  const values = new Map(Object.entries(seed ?? {}))
  const storage = {
    get length() {
      return values.size
    },
    clear() {
      values.clear()
    },
    getItem(key: string) {
      return values.get(key) ?? null
    },
    key(index: number) {
      return Array.from(values.keys())[index] ?? null
    },
    removeItem(key: string) {
      values.delete(key)
    },
    setItem(key: string, value: string) {
      values.set(key, value)
    },
  } satisfies Storage
  vi.stubGlobal('sessionStorage', storage)
  return storage
}

describe('registerUpdatedServiceWorker', () => {
  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
    vi.useRealTimers()
    resetStartupMarksForTest()
    globalThis.__swWebDocumentResumeReady = undefined
  })

  it('registers the manifest service worker URL when it differs', async () => {
    const register = vi.fn().mockResolvedValue({})
    const registration = {
      scope: 'https://example.test/',
    } as ServiceWorkerRegistration

    await registerUpdatedServiceWorker(
      '/sw-a.mjs',
      registration,
      register,
      '/sw-b.mjs',
    )

    expect(register).toHaveBeenCalledWith(
      new URL('/sw-b.mjs', location.href).toString(),
      {
        scope: registration.scope,
      },
    )
  })

  it('does not re-register when the URLs match', async () => {
    const register = vi.fn().mockResolvedValue({})

    const result = await registerUpdatedServiceWorker(
      '/sw-a.mjs',
      undefined,
      register,
      '/sw-a.mjs',
    )

    expect(result).toBeNull()
    expect(register).not.toHaveBeenCalled()
  })
})

describe('WebDocument service worker startup', () => {
  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
    vi.useRealTimers()
    resetStartupMarksForTest()
  })

  it('waits for first-install control without reloading', async () => {
    const reload = vi.fn()
    vi.stubGlobal('location', { href: 'https://example.test/app', reload })
    const serviceWorker = {
      controller: null as ServiceWorker | null,
      addEventListener: vi.fn(),
      register: vi.fn(),
    }
    vi.stubGlobal('navigator', { serviceWorker })
    const control = Promise.withResolvers<ServiceWorker>()
    const sw = { postMessage: vi.fn() } as unknown as ServiceWorker
    const doc = buildTestWebDocument()
    const ready = vi.fn()
    const wb = {
      register: vi.fn().mockResolvedValue({}),
      update: vi.fn(),
      controlling: control.promise,
    }
    const started = doc.initServiceWorker(wb, '/sw.mjs', ready)
    await Promise.resolve()
    expect(reload).not.toHaveBeenCalled()
    expect(ready).not.toHaveBeenCalled()
    serviceWorker.controller = sw
    control.resolve(sw)
    await started
    expect(ready).toHaveBeenCalledOnce()
    expect(reload).not.toHaveBeenCalled()
    expect(wb.register).toHaveBeenCalledWith({ immediate: true })
    expect(wb.update).not.toHaveBeenCalled()
    doc.serviceWorkerPort?.close()
  })

  it('attaches a controlled tab before registration settles or fails offline', async () => {
    const sw = { postMessage: vi.fn() } as unknown as ServiceWorker
    vi.stubGlobal('navigator', {
      serviceWorker: {
        controller: sw,
        addEventListener: vi.fn(),
        register: vi.fn(),
      },
    })
    const registration = Promise.withResolvers<ServiceWorkerRegistration>()
    const doc = buildTestWebDocument()
    const ready = vi.fn()
    const wb = {
      register: vi.fn(() => registration.promise),
      update: vi.fn(),
      controlling: new Promise<ServiceWorker>(() => {}),
    }
    const started = doc.initServiceWorker(wb, '/sw.mjs', ready)
    expect(ready).toHaveBeenCalledOnce()
    expect(doc.serviceWorkerPort).toBeDefined()
    registration.reject(new Error('offline'))
    await started
    expect(ready).toHaveBeenCalledOnce()
    expect(wb.update).not.toHaveBeenCalled()
    doc.serviceWorkerPort?.close()
  })

  it.each([null, {}])(
    'recovers an uncontrolled forced reload only once with installing=%j',
    async (installing) => {
      const reload = vi.fn()
      installSessionStorage()
      vi.stubGlobal('location', { href: 'https://example.test/app', reload })
      vi.spyOn(performance, 'getEntriesByType').mockReturnValue([
        { type: 'reload' } as PerformanceNavigationTiming,
      ])
      vi.stubGlobal('navigator', {
        serviceWorker: {
          controller: null,
          addEventListener: vi.fn(),
          register: vi.fn(),
        },
      })
      const wb = {
        register: vi.fn().mockResolvedValue({ active: {}, installing }),
        update: vi.fn(),
        controlling: new Promise<ServiceWorker>(() => {}),
      }
      await buildTestWebDocument().initServiceWorker(wb, '/sw.mjs')
      expect(reload).toHaveBeenCalledOnce()
      await buildTestWebDocument().initServiceWorker(wb, '/sw.mjs')
      expect(reload).toHaveBeenCalledOnce()
    },
  )

  it('rebinds the tracker port without duplicating the ServiceWorker message listener', async () => {
    installSessionStorage()
    const messageListeners: Array<(ev: MessageEvent) => void> = []
    const controllerChangeListeners: Array<(ev: Event) => void> = []
    const firstPostMessage = vi.fn()
    const secondPostMessage = vi.fn()
    const firstSw = {
      postMessage: firstPostMessage,
    } as unknown as ServiceWorker
    const secondSw = {
      postMessage: secondPostMessage,
    } as unknown as ServiceWorker
    const serviceWorker = {
      controller: firstSw,
      addEventListener: vi.fn((type: string, listener: EventListener) => {
        if (type === 'message') {
          messageListeners.push(listener as (ev: MessageEvent) => void)
        }
        if (type === 'controllerchange') {
          controllerChangeListeners.push(listener as (ev: Event) => void)
        }
      }),
      register: vi.fn(),
    }
    vi.stubGlobal('navigator', { serviceWorker })
    const doc = buildTestWebDocument()
    const wb: TestWorkbox = {
      register: vi.fn().mockResolvedValue({
        scope: 'https://example.test/',
      } as ServiceWorkerRegistration),
      update: vi.fn().mockResolvedValue(undefined),
      controlling: Promise.resolve(firstSw),
    }

    await doc.initServiceWorker(wb, '/sw.mjs')
    serviceWorker.controller = secondSw
    controllerChangeListeners[0](new Event('controllerchange'))

    expect(messageListeners).toHaveLength(1)
    expect(secondPostMessage).toHaveBeenCalledTimes(4)
    expect(secondPostMessage.mock.calls[3]?.[0]).toEqual({
      type: 'bldr-get-pinned-boot-snapshot',
    })
    const [message, transfer] = secondPostMessage.mock.calls[0] as [
      { from?: string; initPort?: MessagePort },
      Transferable[],
    ]
    expect(message.from).toBeTypeOf('string')
    expect(message.initPort).toBeDefined()
    expect(transfer).toHaveLength(1)
    expect(transfer[0]).toBe(message.initPort)

    secondPostMessage.mockClear()
    messageListeners[0](
      new MessageEvent('message', { data: { from: 'sw', init: true } }),
    )
    expect(secondPostMessage).toHaveBeenCalledOnce()
    doc.serviceWorkerPort?.close()
    firstPostMessage.mockClear()
    secondPostMessage.mockClear()
  })

  it('starts the runtime from controllerchange while registration is pending', async () => {
    const controllerChangeListeners: Array<(ev: Event) => void> = []
    installSessionStorage({ 'bldr-sw-controller-reload': '/sw.mjs' })
    vi.stubGlobal('location', {
      href: 'https://example.test/app',
      reload: vi.fn(),
    })
    const sw = { postMessage: vi.fn() } as unknown as ServiceWorker
    const serviceWorker = {
      controller: null as ServiceWorker | null,
      addEventListener: vi.fn((type: string, listener: EventListener) => {
        if (type === 'controllerchange') {
          controllerChangeListeners.push(listener as (ev: Event) => void)
        }
      }),
      register: vi.fn(),
    }
    vi.stubGlobal('navigator', { serviceWorker })

    const doc = buildTestWebDocument()
    const startRuntimeOnce = vi.fn()
    doc.startRuntimeOnce = startRuntimeOnce
    vi.spyOn(
      doc as unknown as { initServiceWorkerPort: (sw: ServiceWorker) => void },
      'initServiceWorkerPort',
    ).mockImplementation(() => {})
    const onControlReady = vi.fn()
    const wb: TestWorkbox = {
      register: vi.fn().mockResolvedValue({
        scope: 'https://example.test/',
      } as ServiceWorkerRegistration),
      update: vi.fn().mockResolvedValue(undefined),
      controlling: new Promise<ServiceWorker>(() => {}),
    }

    void doc.initServiceWorker(wb, '/sw.mjs', onControlReady)
    expect(onControlReady).not.toHaveBeenCalled()
    expect(startRuntimeOnce).not.toHaveBeenCalled()

    serviceWorker.controller = sw
    controllerChangeListeners[0](new Event('controllerchange'))

    expect(startRuntimeOnce).toHaveBeenCalledOnce()
  })

  it('holds the runtime client open until the DedicatedWorker host election resolves', async () => {
    const messageListeners: Array<(ev: MessageEvent) => void> = []
    const controllerChangeListeners: Array<(ev: Event) => void> = []
    installSessionStorage()
    vi.stubGlobal('location', {
      href: 'https://example.test/app',
      reload: vi.fn(),
    })
    const sw = { postMessage: vi.fn() } as unknown as ServiceWorker
    const serviceWorker = {
      controller: sw as ServiceWorker | null,
      addEventListener: vi.fn((type: string, listener: EventListener) => {
        if (type === 'message') {
          messageListeners.push(listener as (ev: MessageEvent) => void)
        }
        if (type === 'controllerchange') {
          controllerChangeListeners.push(listener as (ev: Event) => void)
        }
      }),
      register: vi.fn(),
    }
    vi.stubGlobal('navigator', { serviceWorker })

    // The election is in flight: DedicatedWorkerHostOwner.start() requested
    // the host Web Lock, but neither the grant callback nor the attach query
    // has run, so the role is still pending and no runtime port is bound.
    const doc = buildTestWebDocument()
    doc.runtimeConnected = false
    doc.dedicatedRuntimeHost = { role: 'pending' }
    vi.spyOn(
      doc as unknown as { initServiceWorkerPort: (sw: ServiceWorker) => void },
      'initServiceWorkerPort',
    ).mockImplementation(() => {})
    // The waitConn promise stays deliberately unresolved: the test asserts the
    // open attempt happened, not that the connection succeeded, so no
    // resume-ready seeding outlives the test.
    const waitConn = vi.fn().mockReturnValue(new Promise(() => {}))
    doc.webRuntimeClient.waitConn = waitConn
    const wb: TestWorkbox = {
      register: vi.fn().mockResolvedValue({
        scope: 'https://example.test/',
      } as ServiceWorkerRegistration),
      update: vi.fn().mockResolvedValue(undefined),
      controlling: Promise.resolve(sw),
    }

    await doc.initServiceWorker(wb, '/sw.mjs')

    // Both control-observation routes fire while the role is still pending.
    // Neither may attempt a client open: the attach relay and the runtime port
    // do not exist yet, so the attempt throws webRuntimePort not initialized.
    messageListeners[0](
      new MessageEvent('message', { data: { from: 'sw', init: true } }),
    )
    controllerChangeListeners[0](new Event('controllerchange'))
    await new Promise((resolve) => setTimeout(resolve, 0))
    expect(waitConn).not.toHaveBeenCalled()

    // The election callback resolved the role (startHost ran and bound the
    // runtime port). A control observation on the other handler retries and
    // opens one client.
    doc.dedicatedRuntimeHost!.role = 'host'
    controllerChangeListeners[0](new Event('controllerchange'))
    await new Promise((resolve) => setTimeout(resolve, 0))
    expect(waitConn).toHaveBeenCalledOnce()
  })
})

describe('shouldForceDedicatedWorkers', () => {
  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  it('uses dedicated runtime when explicitly forced', () => {
    vi.stubGlobal('SharedWorker', class {})

    expect(shouldForceDedicatedWorkers(true)).toBe(true)
  })

  it('uses dedicated runtime when SharedWorker is unavailable', () => {
    vi.stubGlobal('SharedWorker', undefined)

    expect(shouldForceDedicatedWorkers(false)).toBe(true)
  })

  it('uses dedicated runtime for Firefox', () => {
    vi.stubGlobal('SharedWorker', class {})
    vi.spyOn(navigator, 'userAgent', 'get').mockReturnValue(
      'Mozilla/5.0 Firefox/147.0',
    )

    expect(shouldForceDedicatedWorkers(false)).toBe(true)
  })

  it('uses SharedWorker runtime in Chrome only when explicitly allowed', () => {
    vi.stubGlobal('SharedWorker', class {})
    vi.spyOn(navigator, 'userAgent', 'get').mockReturnValue(
      'Mozilla/5.0 Chrome/143.0.0.0 Safari/537.36',
    )

    expect(shouldForceDedicatedWorkers()).toBe(true)
    expect(shouldForceDedicatedWorkers(false)).toBe(false)
  })
})

describe('WebDocument resume-ready state', () => {
  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
    vi.useRealTimers()
    resetStartupMarksForTest()
    globalThis.__swWebDocumentResumeReady = undefined
  })

  it('seeds resume-ready only after two visible foreground frames', () => {
    const frames: FrameRequestCallback[] = []
    vi.stubGlobal(
      'requestAnimationFrame',
      vi.fn((cb: FrameRequestCallback) => {
        frames.push(cb)
        return frames.length
      }),
    )
    const mark = vi.spyOn(performance, 'mark').mockImplementation(() => {
      return {} as PerformanceMark
    })
    const doc = buildTestWebDocument()

    doc.scheduleResumeReadySeed()

    expect(globalThis.__swWebDocumentResumeReady).toBeUndefined()
    expect(frames).toHaveLength(1)

    frames.shift()?.(1)
    expect(globalThis.__swWebDocumentResumeReady).toBeUndefined()
    expect(frames).toHaveLength(1)

    frames.shift()?.(2)

    expect(globalThis.__swWebDocumentResumeReady).toMatchObject({
      ready: true,
      documentId: 'document-1',
      runtimeId: 'runtime-1',
      hidden: false,
      sequence: 1,
    })
    expect(mark).toHaveBeenCalledWith(
      `${startupMarkPrefix}web-document.resume-ready`,
      expect.objectContaining({
        detail: expect.objectContaining({
          label: 'web-document.resume-ready',
          documentId: 'document-1',
          runtimeId: 'runtime-1',
          sequence: 1,
        }),
      }),
    )
  })

  it('notifies connected clients after resume-ready is seeded', () => {
    const frames: FrameRequestCallback[] = []
    vi.stubGlobal(
      'requestAnimationFrame',
      vi.fn((cb: FrameRequestCallback) => {
        frames.push(cb)
        return frames.length
      }),
    )
    vi.spyOn(performance, 'mark').mockImplementation(() => {
      return {} as PerformanceMark
    })
    const serviceWorkerPostMessage = vi.fn()
    const workerPostMessage = vi.fn()
    const doc = buildTestWebDocument()
    doc.serviceWorkerPort = {
      postMessage: serviceWorkerPostMessage,
    } as unknown as MessagePort
    doc.webWorkers = {
      'worker-1': {
        port: {
          postMessage: workerPostMessage,
        } as unknown as MessagePort,
      },
    }

    doc.scheduleResumeReadySeed()
    frames.shift()?.(1)
    frames.shift()?.(2)

    expect(serviceWorkerPostMessage).toHaveBeenCalledWith({
      from: 'document-1',
      resumeReady: true,
      runtimeConnected: true,
    })
    expect(workerPostMessage).toHaveBeenCalledWith({
      from: 'document-1',
      resumeReady: true,
      runtimeConnected: true,
    })
  })

  it('does not seed resume-ready while hidden', () => {
    const raf = vi.fn()
    vi.stubGlobal('requestAnimationFrame', raf)
    const doc = buildTestWebDocument(true)

    doc.scheduleResumeReadySeed()

    expect(raf).not.toHaveBeenCalled()
    expect(globalThis.__swWebDocumentResumeReady).toBeUndefined()
  })

  it('opens streams while hidden after runtime connects', async () => {
    const fake = installFakeMessageChannel()
    const doc = buildTestWebDocument(true)
    doc.runtimeConnected = true
    doc.resumeReady = false
    const waitForRuntimeConnected = Reflect.get(
      doc,
      'waitForRuntimeConnected',
    ) as (this: TestWebDocument) => Promise<RuntimeClientStreamOpenGateResult>
    const client = new WebRuntimeClient(
      'runtime-1',
      'document-1',
      WebRuntimeClientType.WebRuntimeClientType_WEB_DOCUMENT,
      vi.fn(),
      null,
      null,
      undefined,
      undefined,
      waitForRuntimeConnected.bind(doc),
    )
    Reflect.set(client, 'generation', {
      id: 1,
      state: 'connected',
      webRuntimeId: 'runtime-1',
      clientId: 'document-1',
      clientType: WebRuntimeClientType.WebRuntimeClientType_WEB_DOCUMENT,
    })
    Reflect.set(client, 'generationAbortController', new AbortController())
    Reflect.set(client, 'clientChannel', fake.port())

    const openPromise = client.openStream()
    await vi.waitFor(() => {
      expect(fake.channels).toHaveLength(1)
    })
    expect(globalThis.__swWebDocumentResumeReady).toBeUndefined()

    fake.channels[0].port1.onmessage?.({
      data: { from: 'runtime-1', ack: true, opened: true },
    } as MessageEvent)
    await expect(openPromise).resolves.toBeDefined()
    client.close()
  })

  it('clears and reseeds resume-ready across foreground resumes', () => {
    const frames: FrameRequestCallback[] = []
    vi.stubGlobal(
      'requestAnimationFrame',
      vi.fn((cb: FrameRequestCallback) => {
        frames.push(cb)
        return frames.length
      }),
    )
    const mark = vi.spyOn(performance, 'mark').mockImplementation(() => {
      return {} as PerformanceMark
    })
    const workerPostMessage = vi.fn()
    const doc = buildTestWebDocument()
    doc.webWorkers = {
      'worker-1': {
        port: {
          postMessage: workerPostMessage,
        } as unknown as MessagePort,
      },
    }

    doc.scheduleResumeReadySeed()
    frames.shift()?.(1)
    frames.shift()?.(2)

    expect(globalThis.__swWebDocumentResumeReady?.sequence).toBe(1)
    workerPostMessage.mockClear()

    doc.onVisibilityChange(true)

    expect(doc.resumeReady).toBe(false)
    expect(globalThis.__swWebDocumentResumeReady).toBeUndefined()
    expect(workerPostMessage).toHaveBeenCalledWith({
      from: 'document-1',
      resumeReady: false,
      runtimeConnected: true,
    })
    expect(mark).toHaveBeenCalledWith(
      `${startupMarkPrefix}web-document.resume-not-ready`,
      expect.objectContaining({
        detail: expect.objectContaining({
          label: 'web-document.resume-not-ready',
          reason: 'hidden',
          sequence: expect.any(Number),
        }),
      }),
    )

    doc.onVisibilityChange(false)
    frames.shift()?.(3)
    frames.shift()?.(4)

    expect(globalThis.__swWebDocumentResumeReady).toMatchObject({
      ready: true,
      documentId: 'document-1',
      runtimeId: 'runtime-1',
      hidden: false,
      sequence: 2,
    })
  })

  it('keeps stream-open failures observable after resume-ready is seeded', async () => {
    const err = new Error('stream-open failed')
    const doc = buildTestWebDocument()
    doc.resumeReady = true
    globalThis.__swWebDocumentResumeReady = {
      ready: true,
      documentId: 'document-1',
      runtimeId: 'runtime-1',
      hidden: false,
      sequence: 1,
    }
    doc.webRuntimeClient = {
      openStream: vi.fn().mockRejectedValue(err),
    }

    await expect(doc.openWebDocumentHostStream()).rejects.toThrow(
      'stream-open failed',
    )
  })

  it('does not schedule a timer retry when runtime connection fails', async () => {
    vi.useFakeTimers()
    const doc = buildTestWebDocument()
    const waitConn = vi.fn().mockRejectedValue(new Error('runtime unavailable'))
    doc.webRuntimeClient = {
      openStream: vi.fn(),
      waitConn,
    }
    const setTimeout = vi.spyOn(globalThis, 'setTimeout')

    doc.taskEnsureWebRuntimeConn()
    await Promise.resolve()
    await Promise.resolve()

    expect(waitConn).toHaveBeenCalledTimes(1)

    await vi.advanceTimersByTimeAsync(1000)

    expect(waitConn).toHaveBeenCalledTimes(1)
    expect(setTimeout).not.toHaveBeenCalledWith(expect.any(Function), 100)
  })
})

describe('WebDocument plugin generation state', () => {
  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
    resetStartupMarksForTest()
  })

  it('publishes frontend, capability, and running states from the worker ready marker', () => {
    vi.spyOn(performance, 'mark').mockImplementation(() => {
      return {} as PerformanceMark
    })
    const doc = buildTestWebDocument()
    const worker = buildTestWorker()
    doc.webWorkers = {
      'worker-1': worker,
    }

    doc.onWebWorkerMessage('worker-1', {
      data: {
        from: 'worker-1',
        ready: true,
      },
    } as MessageEvent)

    expect(worker.ready).toBe(true)
    expect(worker.generationState).toBe(WebWorkerGenerationState.RUNNING)
    expect(doc.notifyWebWorkerUpdated).toHaveBeenCalledWith(
      'worker-1',
      false,
      false,
      false,
      undefined,
      WebWorkerGenerationState.FRONTEND_READY,
      '',
    )
    expect(doc.notifyWebWorkerUpdated).toHaveBeenCalledWith(
      'worker-1',
      false,
      false,
      false,
      undefined,
      WebWorkerGenerationState.CAPABILITY_READY,
      '',
    )
    expect(doc.notifyWebWorkerUpdated).toHaveBeenCalledWith(
      'worker-1',
      false,
      false,
      true,
      undefined,
      WebWorkerGenerationState.RUNNING,
      '',
    )
  })

  it('classifies fatal worker close as terminal failure', () => {
    const doc = buildTestWebDocument()
    const port = { close: vi.fn() } as unknown as MessagePort
    const worker = buildTestWorker(port)
    doc.webWorkers = {
      'worker-1': worker,
    }

    doc.onWebWorkerMessage('worker-1', {
      data: {
        from: 'worker-1',
        close: true,
        failureReason: 'fatal wasm exit',
      },
    } as MessageEvent)

    expect(port.close).toHaveBeenCalled()
    expect(doc.webWorkers['worker-1']).toBeUndefined()
    expect(doc.notifyWebWorkerUpdated).toHaveBeenCalledWith(
      'worker-1',
      true,
      false,
      false,
      'fatal wasm exit',
      WebWorkerGenerationState.TERMINAL_FAILURE,
      '',
    )
  })

  it('classifies controlled stream reset separately from terminal failure', () => {
    const doc = buildTestWebDocument()
    const port = { close: vi.fn() } as unknown as MessagePort
    const worker = buildTestWorker(port)
    doc.webWorkers = {
      'worker-1': worker,
    }

    doc.onWebWorkerMessage('worker-1', {
      data: {
        from: 'worker-1',
        close: true,
        failureReason: 'StreamResetError: stream reset',
      },
    } as MessageEvent)

    expect(doc.notifyWebWorkerUpdated).toHaveBeenCalledWith(
      'worker-1',
      true,
      false,
      false,
      'StreamResetError: stream reset',
      WebWorkerGenerationState.CONTROLLED_STREAM_RESET,
      '',
    )
  })

  it('classifies startup timeout separately from terminal failure', () => {
    const doc = buildTestWebDocument()
    const port = { close: vi.fn() } as unknown as MessagePort
    const worker = buildTestWorker(port)
    doc.webWorkers = {
      'worker-1': worker,
    }

    doc.onWebWorkerMessage('worker-1', {
      data: {
        from: 'worker-1',
        close: true,
        failureReason: 'startup timeout waiting for capability',
      },
    } as MessageEvent)

    expect(doc.notifyWebWorkerUpdated).toHaveBeenCalledWith(
      'worker-1',
      true,
      false,
      false,
      'startup timeout waiting for capability',
      WebWorkerGenerationState.STARTUP_TIMEOUT,
      '',
    )
  })

  it('publishes ready markers as a running generation', () => {
    const doc = buildTestWebDocument()
    const worker = buildTestWorker()
    doc.webWorkers = {
      'worker-1': worker,
    }

    doc.onWebWorkerMessage('worker-1', {
      data: {
        from: 'worker-1',
        ready: true,
      },
    } as MessageEvent)

    expect(worker.generationState).toBe(WebWorkerGenerationState.RUNNING)
    expect(doc.notifyWebWorkerUpdated).toHaveBeenCalledWith(
      'worker-1',
      false,
      false,
      true,
      undefined,
      WebWorkerGenerationState.RUNNING,
      '',
    )
  })

  it('does not create plugin workers when singleton ownership is unavailable', async () => {
    const doc = buildTestWebDocument()
    doc.pluginSingletonReady = Promise.reject(
      new Error('Web Locks unavailable'),
    )
    doc.pluginSingletonReady.catch(() => {})

    await expect(
      WebDocument.prototype.createWebWorker.call(doc, {
        id: 'worker-1',
        path: '/worker.js',
        initData: new Uint8Array([1]),
      }),
    ).resolves.toEqual({ created: false, shared: false })

    expect(globalThis.__swStartupMarks?.map((mark) => mark.label)).toEqual([
      'worker.create-request-received',
      'singleton-lock.wait-start',
    ])
  })

  it('holds the plugin singleton lock until the document closes', async () => {
    const lockRequest = vi.fn(
      (
        _name: string,
        _opts: { signal: AbortSignal },
        callback: () => Promise<void>,
      ) => {
        void callback()
        return new Promise<void>(() => {})
      },
    )
    vi.stubGlobal('navigator', {
      locks: {
        request: lockRequest,
      },
    })

    const doc = buildTestWebDocument(true)
    doc.pluginSingletonLockEnabled = true

    expect(
      await WebDocument.prototype.buildWebDocumentStatusSnapshot.call(doc),
    ).toMatchObject({
      hidden: true,
      pluginWorkersBlocked: true,
    })

    doc.refreshPluginSingletonLock()
    expect(lockRequest).toHaveBeenCalledOnce()
    expect(lockRequest.mock.calls[0][0]).toBe('bldr-plugin-singleton-runtime-1')
    await expect(doc.pluginSingletonReady).resolves.toBeUndefined()
    expect(doc.webStatusStream.pushChangeEvent).toHaveBeenCalledWith({
      hidden: true,
      pluginWorkersBlocked: false,
    })
    expect(
      await WebDocument.prototype.buildWebDocumentStatusSnapshot.call(doc),
    ).toMatchObject({
      hidden: true,
      pluginWorkersBlocked: false,
    })

    const singletonAbort = doc.singletonAbort
    expect(singletonAbort).toBeDefined()
    doc.hidden = true
    doc.refreshPluginSingletonLock()
    expect(singletonAbort?.signal.aborted).toBe(false)
    expect(doc.singletonAbort).toBe(singletonAbort)
    expect(lockRequest).toHaveBeenCalledOnce()
  })

  it('re-arms the liveness lock when a suspend releases it and the document becomes visible', async () => {
    const lockRequest = vi.fn(
      (
        _name: string,
        _opts: { signal: AbortSignal },
        callback: () => Promise<void> | undefined,
      ) => {
        void callback()
        return new Promise<void>(() => {})
      },
    )
    vi.stubGlobal('navigator', {
      locks: { request: lockRequest },
    })

    const doc = buildTestWebDocument(true)
    // A background/bfcache suspend released the liveness lock: the state is
    // idle even though the document still believes it is connected.
    doc.webDocumentLivenessLockState = 'idle'
    const waitConn = vi.fn().mockResolvedValue(undefined)
    doc.webRuntimeClient = {
      openStream: vi.fn(),
      waitConn,
    }

    doc.onVisibilityChange(false)

    expect(lockRequest).toHaveBeenCalledOnce()
    expect(lockRequest.mock.calls[0][0]).toBe('bldr-doc-document-1')
    expect(doc.webDocumentLivenessLockState).toBe('held')
    await Promise.resolve()
    await Promise.resolve()
    expect(waitConn).toHaveBeenCalledOnce()
  })

  it('registers with the ServiceWorker only once the liveness lock is held', () => {
    let grant: (() => Promise<void> | undefined) | undefined
    const lockRequest = vi.fn(
      (
        _name: string,
        _opts: { signal: AbortSignal },
        callback: () => Promise<void> | undefined,
      ) => {
        grant = callback
        return new Promise<void>(() => {})
      },
    )
    vi.stubGlobal('navigator', {
      locks: { request: lockRequest },
    })

    const doc = buildTestWebDocument()
    doc.webDocumentLivenessLockState = 'idle'
    const taskEnsureWebRuntimeConn = vi.fn()
    doc.taskEnsureWebRuntimeConn = taskEnsureWebRuntimeConn

    const postMessage = vi.fn()
    doc.initServiceWorkerPort({ postMessage })
    expect(postMessage).not.toHaveBeenCalled()

    void grant?.()
    expect(doc.webDocumentLivenessLockState).toBe('held')
    expect(postMessage).toHaveBeenCalledOnce()
    expect(taskEnsureWebRuntimeConn).not.toHaveBeenCalled()

    doc.startWebRuntimeConnection()
    expect(lockRequest).toHaveBeenCalledOnce()
    expect(taskEnsureWebRuntimeConn).toHaveBeenCalledOnce()
  })

  it('routes attached DedicatedWorker runtime clients through the elected host owner', async () => {
    const doc = buildTestWebDocument()
    const runtimePort = new MessageChannel().port1
    const openClientChannel = vi.fn().mockResolvedValue(runtimePort)
    doc.dedicatedRuntimeHost = {
      role: 'attached',
      openClientChannel,
    }
    const init: WebRuntimeClientInit = {
      webRuntimeId: 'runtime-1',
      clientUuid: 'document-1',
      clientType: WebRuntimeClientType.WebRuntimeClientType_WEB_DOCUMENT,
    }

    await expect(doc.openWebRuntimeClient(init)).resolves.toBe(runtimePort)

    expect(openClientChannel).toHaveBeenCalledWith(init)
  })

  it('reattaches DedicatedWorker documents when the host relay closes', async () => {
    const doc = buildTestWebDocument()
    doc.runtimeConnected = true
    doc.resumeReady = true
    doc.webDocumentLivenessLockState = 'held'
    const rerouteChannel = vi.fn().mockResolvedValue(undefined)
    const waitConn = vi.fn().mockResolvedValue(undefined)
    doc.dedicatedRuntimeHost = {
      role: 'attached',
      connectedHostDocumentId: 'host-document',
      connectedHostGeneration: 'generation-1',
    }
    doc.webRuntimeClient = {
      openStream: vi.fn(),
      rerouteChannel,
      waitConn,
    }

    doc.onWebDocumentClientMessage({
      data: {
        from: 'tracker-client',
        dedicatedRuntimeHostLost: {
          webDocumentId: 'host-document',
          hostGeneration: 'generation-1',
          reason: 'host closed',
        },
      },
    } as MessageEvent)

    expect(doc.runtimeConnected).toBe(false)
    expect(doc.resumeReady).toBe(false)
    expect(rerouteChannel).toHaveBeenCalledWith({
      reconnect: false,
      runtimeLost: true,
    })
    await vi.waitFor(() => expect(waitConn).toHaveBeenCalledOnce())
    await vi.waitFor(() => expect(doc.runtimeConnected).toBe(true))
  })

  it('ignores host loss from an obsolete DedicatedWorker route', () => {
    const doc = buildTestWebDocument()
    doc.runtimeConnected = true
    doc.resumeReady = true
    const rerouteChannel = vi.fn().mockResolvedValue(undefined)
    doc.dedicatedRuntimeHost = {
      role: 'attached',
      connectedHostDocumentId: 'host-document-2',
      connectedHostGeneration: 'generation-2',
    }
    doc.webRuntimeClient = {
      openStream: vi.fn(),
      rerouteChannel,
    }

    doc.onWebDocumentClientMessage({
      data: {
        from: 'tracker-client',
        dedicatedRuntimeHostLost: {
          webDocumentId: 'host-document-1',
          hostGeneration: 'generation-1',
          reason: 'old host closed',
        },
      },
    } as MessageEvent)

    expect(doc.runtimeConnected).toBe(true)
    expect(doc.resumeReady).toBe(true)
    expect(rerouteChannel).not.toHaveBeenCalled()
    expect(
      (globalThis.__swStartupMarks ?? []).map((mark) => mark.label),
    ).not.toContain('dedicated-host.lost')
  })

  it('rejects runtime relay requests from an attached DedicatedWorker non-host', async () => {
    const doc = buildTestWebDocument()
    doc.dedicatedRuntimeHost = {
      role: 'attached',
    }
    const { port1, port2 } = new MessageChannel()
    const ack = new Promise<ConnectWebRuntimeAck>((resolve) => {
      port1.onmessage = (ev: MessageEvent<ConnectWebRuntimeAck>) => {
        resolve(ev.data)
      }
      port1.start()
    })
    const init = WebRuntimeClientInit.toBinary({
      webRuntimeId: 'runtime-1',
      clientUuid: 'service-worker',
      clientType: WebRuntimeClientType.WebRuntimeClientType_SERVICE_WORKER,
    })

    void doc.handleClientConnectWebRuntime('service-worker', init, port2)

    await expect(ack).resolves.toMatchObject({
      from: 'document-1',
      error: 'dedicated runtime host role is attached',
    })
    expect(globalThis.__swStartupMarks?.map((mark) => mark.label)).toContain(
      'dedicated-host.attach-relay-rejected',
    )
    port1.close()
  })

  it('keeps dedicated plugin workers running when the document becomes hidden', () => {
    const doc = buildTestWebDocument()
    const dedicatedPlugin = buildTestWorker()
    dedicatedPlugin.ready = true
    const sharedPlugin = buildTestWorker()
    sharedPlugin.isShared = true
    const dedicatedNonPlugin = buildTestWorker()
    dedicatedNonPlugin.plugin = false
    doc.webWorkers = {
      'plugin-dedicated': dedicatedPlugin,
      'plugin-shared': sharedPlugin,
      'non-plugin-dedicated': dedicatedNonPlugin,
    }

    doc.onVisibilityChange(true)

    expect(doc.webWorkers['plugin-dedicated']).toBe(dedicatedPlugin)
    expect(doc.webWorkers['plugin-shared']).toBe(sharedPlugin)
    expect(doc.webWorkers['non-plugin-dedicated']).toBe(dedicatedNonPlugin)
    expect(dedicatedPlugin.close).not.toHaveBeenCalled()
    expect(sharedPlugin.close).not.toHaveBeenCalled()
    expect(dedicatedNonPlugin.close).not.toHaveBeenCalled()
    expect(dedicatedPlugin.generationState).not.toBe(
      WebWorkerGenerationState.LIFECYCLE_HIDDEN,
    )
  })

  it('publishes normal stop for explicit worker removal', async () => {
    const doc = buildTestWebDocument()
    const worker = buildTestWorker()
    worker.ready = true
    doc.webWorkers = {
      'worker-1': worker,
    }

    await doc.removeWebWorker({ id: 'worker-1' })

    expect(worker.close).toHaveBeenCalledOnce()
    expect(doc.webWorkers['worker-1']).toBeUndefined()
    expect(doc.notifyWebWorkerUpdated).toHaveBeenCalledWith(
      'worker-1',
      true,
      false,
      true,
      undefined,
      WebWorkerGenerationState.NORMAL_STOP,
      '',
    )
  })

  it('does not remove a replacement worker through a stale generation', async () => {
    const doc = buildTestWebDocument()
    const replacement = buildTestWorker()
    replacement.generation = 'generation-b'
    doc.webWorkers = {
      'worker-1': replacement,
    }

    await expect(
      doc.removeWebWorker({ id: 'worker-1', generation: 'generation-a' }),
    ).resolves.toEqual({ removed: false })

    expect(doc.webWorkers['worker-1']).toBe(replacement)
    expect(replacement.close).not.toHaveBeenCalled()

    await expect(
      doc.removeWebWorker({ id: 'worker-1', generation: 'generation-b' }),
    ).resolves.toEqual({ removed: true })
    expect(replacement.close).toHaveBeenCalledOnce()
  })

  it('scopes SharedWorker identity only when a generation is present', async () => {
    const sharedWorkers = installFakeSharedWorker()
    const doc = buildTestWebDocument()
    doc.forceDedicatedWorkers = false

    await expect(
      WebDocument.prototype.createWebWorker.call(doc, {
        id: 'worker-shared',
        path: '/b/pd/web/web.mjs',
        workerMode: WebWorkerMode.WORKER_MODE_SHARED,
      }),
    ).resolves.toEqual({ created: true, shared: true })
    await expect(
      WebDocument.prototype.createWebWorker.call(doc, {
        id: 'worker-shared',
        generation: 'generation-a',
        path: '/b/pd/web/web.mjs',
        workerMode: WebWorkerMode.WORKER_MODE_SHARED,
      }),
    ).resolves.toEqual({ created: true, shared: true })
    await expect(
      WebDocument.prototype.createWebWorker.call(doc, {
        id: 'worker-shared',
        generation: 'generation-a',
        path: '/b/pd/web/web.mjs',
        workerMode: WebWorkerMode.WORKER_MODE_SHARED,
      }),
    ).resolves.toEqual({ created: true, shared: true })
    await expect(
      WebDocument.prototype.createWebWorker.call(doc, {
        id: 'worker-shared',
        generation: 'generation-b',
        path: '/b/pd/web/web.mjs',
        workerMode: WebWorkerMode.WORKER_MODE_SHARED,
      }),
    ).resolves.toEqual({ created: true, shared: true })

    const [legacyWorker, firstWorker, sameGenerationWorker, replacementWorker] =
      sharedWorkers
    if (
      !legacyWorker ||
      !firstWorker ||
      !sameGenerationWorker ||
      !replacementWorker
    ) {
      throw new Error('expected SharedWorker generations')
    }
    expect(String(firstWorker.url)).toContain('/shw.mjs')
    expect(firstWorker.options).toMatchObject({ type: 'module' })
    expect(legacyWorker.options?.name).toBe('worker-shared?s=/b/pd/web/web.mjs')
    expect(firstWorker.options?.name).toContain('g=generation-a')
    expect(sameGenerationWorker.options?.name).toBe(firstWorker.options?.name)
    expect(replacementWorker.options?.name).toContain('g=generation-b')
    expect(firstWorker.options?.name).not.toBe(replacementWorker.options?.name)
    expect(replacementWorker.port.postMessage).toHaveBeenCalledWith(
      expect.objectContaining({
        from: 'document-1',
        initPort: expect.any(Object),
      }),
      [expect.any(Object)],
    )
  })

  it('records worker spawn and reap metric fields', async () => {
    installFakeDedicatedWorker()
    const doc = buildTestWebDocument()

    await WebDocument.prototype.createWebWorker.call(doc, {
      id: 'worker-1',
      path: '/b/pd/web/web.mjs',
      workerMode: WebWorkerMode.WORKER_MODE_DEDICATED,
    })

    const createReady = globalThis.__swStartupMarks?.find(
      (mark) => mark.label === 'worker.create-ready',
    )
    expect(createReady?.detail).toMatchObject({
      workerId: 'worker-1',
      activeWorkerCountBefore: 0,
      activeWorkerCountAfter: 1,
      replacedWorker: false,
      shared: false,
    })

    await doc.removeWebWorker({ id: 'worker-1' })

    const removeReady = globalThis.__swStartupMarks?.find(
      (mark) => mark.label === 'worker.remove-ready',
    )
    expect(removeReady?.detail).toMatchObject({
      workerId: 'worker-1',
      activeWorkerCountBefore: 1,
      activeWorkerCountAfter: 0,
      removed: true,
      shared: false,
    })
  })

  it('terminates unready dedicated workers immediately on replacement', async () => {
    vi.useFakeTimers()
    const setTimeoutSpy = vi.spyOn(globalThis, 'setTimeout')
    const workers = installFakeDedicatedWorker()
    const doc = buildTestWebDocument()

    await WebDocument.prototype.createWebWorker.call(doc, {
      id: 'worker-1',
      path: '/b/pd/web/web.mjs',
      initData: new Uint8Array([1]),
      workerMode: WebWorkerMode.WORKER_MODE_DEDICATED,
    })
    await WebDocument.prototype.createWebWorker.call(doc, {
      id: 'worker-1',
      path: '/b/pd/web/web.mjs',
      initData: new Uint8Array([2]),
      workerMode: WebWorkerMode.WORKER_MODE_DEDICATED,
    })

    expect(workers).toHaveLength(2)
    expect(workers[0].terminate).toHaveBeenCalledOnce()
    expect(setTimeoutSpy).not.toHaveBeenCalledWith(expect.any(Function), 1000)
  })

  // A create waits for the worker it replaces and for the detected config. Each
  // event that takes its id away meanwhile must leave no worker behind.
  describe.each(['shutdown', 'detection'])('during %s', (wait) => {
    // startCreate starts a create that waits, and returns what ends the wait.
    async function startCreate() {
      const workers = installFakeDedicatedWorker()
      const doc = buildTestWebDocument()
      const gate = Promise.withResolvers<void>()
      const old = buildTestWorker()
      old.generation = 'generation-a'
      if (wait === 'shutdown') {
        old.close.mockReturnValue(gate.promise)
      } else {
        const detected = doc.workerCommsDetect
        doc.workerCommsDetect = gate.promise.then(() => detected)
      }
      doc.webWorkers = { 'worker-1': old }
      const create = (generation: string) =>
        WebDocument.prototype.createWebWorker.call(doc, {
          id: 'worker-1',
          generation,
          path: '/b/pd/web/web.mjs',
          initData: new Uint8Array([1]),
        })
      const created = create('generation-b')
      await vi.waitFor(() => expect(old.close).toHaveBeenCalledOnce())
      return { workers, doc, create, created, resume: gate.resolve }
    }

    it('creates no worker once the document closes', async () => {
      const { workers, doc, created, resume } = await startCreate()
      Object.assign(doc, {
        client: { setOpenStreamFn: vi.fn() },
        webRuntimeClient: { close: vi.fn() },
        emit: vi.fn(),
      })
      WebDocument.prototype.close.call(doc)
      resume()
      await expect(created).resolves.toEqual({ created: false, shared: false })
      expect(workers).toHaveLength(0)
      expect(doc.webWorkers).toEqual({})
    })

    it('creates no worker once the runtime fails', async () => {
      const { workers, doc, created, resume } = await startCreate()
      const fail = vi.fn()
      Object.assign(doc, { dedicatedRuntimeHost: { role: 'host', fail } })
      doc.handleRuntimeFailed('runtime exited')
      resume()
      await expect(created).resolves.toEqual({ created: false, shared: false })
      expect(fail).toHaveBeenCalledOnce()
      expect(workers).toHaveLength(0)
    })

    it('creates no worker once its generation is removed', async () => {
      const { workers, doc, created, resume } = await startCreate()
      await expect(
        doc.removeWebWorker({ id: 'worker-1', generation: 'generation-a' }),
      ).resolves.toEqual({ removed: false })
      await expect(
        doc.removeWebWorker({ id: 'worker-1', generation: 'generation-b' }),
      ).resolves.toEqual({ removed: true })
      resume()
      await expect(created).resolves.toEqual({ created: false, shared: false })
      expect(workers).toHaveLength(0)
    })

    it('leaves the id to a later request', async () => {
      const { workers, doc, create, created, resume } = await startCreate()
      const later = create('generation-c')
      resume()
      await expect(created).resolves.toEqual({ created: false, shared: false })
      await expect(later).resolves.toEqual({ created: true, shared: false })
      expect(workers).toHaveLength(1)
      expect(doc.webWorkers['worker-1'].generation).toBe('generation-c')
    })
  })

  it('keeps the dedicated worker shutdown grace after startup is ready', async () => {
    vi.useFakeTimers()
    const workers = installFakeDedicatedWorker()
    const doc = buildTestWebDocument()

    await WebDocument.prototype.createWebWorker.call(doc, {
      id: 'worker-1',
      path: '/b/pd/web/web.mjs',
      initData: new Uint8Array([1]),
      workerMode: WebWorkerMode.WORKER_MODE_DEDICATED,
    })
    doc.onWebWorkerMessage('worker-1', {
      data: {
        from: 'worker-1',
        ready: true,
      },
    } as MessageEvent)

    const replacement = WebDocument.prototype.createWebWorker.call(doc, {
      id: 'worker-1',
      path: '/b/pd/web/web.mjs',
      initData: new Uint8Array([2]),
      workerMode: WebWorkerMode.WORKER_MODE_DEDICATED,
    })
    await Promise.resolve()

    expect(workers).toHaveLength(1)
    expect(workers[0].terminate).not.toHaveBeenCalled()

    await vi.advanceTimersByTimeAsync(1000)
    await replacement

    expect(workers).toHaveLength(2)
    expect(workers[0].terminate).toHaveBeenCalledOnce()
  })

  // A dedicated worker created just before a ServiceWorker controller change
  // loads its wrapper through the outgoing controller and can hang forever
  // without an error event, as the 0.57.34 format upgrade reload showed.
  it('recreates unready dedicated workers when the controller changes', async () => {
    installSessionStorage()
    const workers = installFakeDedicatedWorker()
    const controllerChangeListeners: Array<(ev: Event) => void> = []
    const firstSw = { postMessage: vi.fn() } as unknown as ServiceWorker
    const secondSw = { postMessage: vi.fn() } as unknown as ServiceWorker
    const serviceWorker = {
      controller: firstSw,
      addEventListener: vi.fn((type: string, listener: EventListener) => {
        if (type === 'controllerchange') {
          controllerChangeListeners.push(listener as (ev: Event) => void)
        }
      }),
      register: vi.fn(),
    }
    vi.stubGlobal('navigator', { serviceWorker })
    const doc = buildTestWebDocument()
    const wb: TestWorkbox = {
      register: vi.fn().mockResolvedValue({
        scope: 'https://example.test/',
      } as ServiceWorkerRegistration),
      update: vi.fn().mockResolvedValue(undefined),
      controlling: Promise.resolve(firstSw),
    }
    await doc.initServiceWorker(wb, '/sw.mjs')

    await WebDocument.prototype.createWebWorker.call(doc, {
      id: 'stuck',
      generation: 'exec/1',
      path: '/b/pd/core/core.mjs',
      initData: new Uint8Array([1]),
      workerMode: WebWorkerMode.WORKER_MODE_DEDICATED,
    })
    await WebDocument.prototype.createWebWorker.call(doc, {
      id: 'running',
      path: '/b/pd/web/web.mjs',
      initData: new Uint8Array([2]),
      workerMode: WebWorkerMode.WORKER_MODE_DEDICATED,
    })
    doc.onWebWorkerMessage('running', {
      data: { from: 'running', ready: true },
    } as MessageEvent)
    expect(workers).toHaveLength(2)

    serviceWorker.controller = secondSw
    controllerChangeListeners[0](new Event('controllerchange'))

    await vi.waitFor(() => {
      expect(workers).toHaveLength(3)
    })
    expect(workers[0].terminate).toHaveBeenCalledOnce()
    expect(workers[1].terminate).not.toHaveBeenCalled()
    expect(workers[2].url).toBe(workers[0].url)
    expect(doc.webWorkers.stuck?.generation).toBe('exec/1')
  })

  it('opens and terminates OPFS bridge workers with the requester lifecycle', async () => {
    const workers = installFakeDedicatedWorker()
    const requesterPort = {
      postMessage: vi.fn(),
    } as unknown as MessagePort
    const doc = buildTestWebDocument()
    doc.webWorkers = {
      'worker-1': buildTestWorker(requesterPort),
    }

    doc.onWebDocumentClientMessage({
      data: {
        from: 'worker-1',
        openOpfsWorker: { requestId: 'opfs-1' },
      },
    } as MessageEvent)

    expect(workers).toHaveLength(1)
    expect(String(workers[0].url)).toContain('opfs-worker')
    expect(workers[0].postMessage).toHaveBeenCalledWith(
      {
        from: 'document-1',
        initPort: expect.any(Object),
      },
      [expect.any(Object)],
    )
    const initCall = workers[0].postMessage.mock.calls[0]
    if (!initCall) {
      throw new Error('expected an OPFS initPort postMessage')
    }
    const [readyPort] = initCall[1] as [MessagePort]
    readyPort.postMessage({ opfsWorkerReady: true })
    await vi.waitFor(() => {
      expect(requesterPort.postMessage).toHaveBeenCalledWith(
        {
          from: 'document-1',
          openOpfsWorkerAck: {
            from: 'document-1',
            requestId: 'opfs-1',
          },
        },
        [expect.any(Object)],
      )
    })

    await doc.removeWebWorker({ id: 'worker-1' })

    expect(workers[0].terminate).toHaveBeenCalledOnce()
  })

  it('serves the engine runtime OPFS bridge over the broker port and marks ready', async () => {
    const workers = installFakeDedicatedWorker()
    const brokerPost = vi.fn()
    const brokerPort = {
      postMessage: brokerPost,
    } as unknown as MessagePort
    const doc = buildTestWebDocument()

    doc.onRuntimeOpfsBrokerMessage(brokerPort, {
      data: {
        from: 'runtime-worker-1',
        openOpfsWorker: { requestId: 'runtime-opfs-1' },
      },
    } as MessageEvent)

    expect(workers).toHaveLength(1)
    expect(String(workers[0].url)).toContain('opfs-worker')

    const initCall = workers[0].postMessage.mock.calls[0]
    if (!initCall) {
      throw new Error('expected an OPFS initPort postMessage')
    }
    const [readyPort] = initCall[1] as [MessagePort]
    readyPort.postMessage({ opfsWorkerReady: true })

    await vi.waitFor(() => {
      expect(brokerPost).toHaveBeenCalledWith(
        {
          from: 'document-1',
          openOpfsWorkerAck: {
            from: 'document-1',
            requestId: 'runtime-opfs-1',
          },
        },
        [expect.any(Object)],
      )
    })
    expect(globalThis.__swStartupMarks?.map((mark) => mark.label)).toContain(
      'runtime.opfs-bridge-ready',
    )

    // The transferred port must be a live conduit to the OPFS worker end, not a
    // dead or wrong port: a message from the worker end (readyPort) is delivered
    // on the port handed to the runtime.
    const ackCall = brokerPost.mock.calls.find(
      (call) => (call[0] as WebDocumentToClient).openOpfsWorkerAck,
    )
    if (!ackCall) {
      throw new Error('expected an openOpfsWorkerAck')
    }
    const [bridgePort] = ackCall[1] as [MessagePort]
    const delivered = new Promise<unknown>((resolve) => {
      bridgePort.onmessage = (ev: MessageEvent) => resolve(ev.data)
      bridgePort.start()
    })
    readyPort.postMessage({ id: 7, ok: true, result: 'root' })
    expect(await delivered).toEqual({ id: 7, ok: true, result: 'root' })
  })

  it('tears down the runtime OPFS worker and skips the ready mark when the ack transfer fails', async () => {
    const workers = installFakeDedicatedWorker()
    const brokerPort = {
      postMessage: vi.fn(() => {
        throw new Error('broker port closed')
      }),
    } as unknown as MessagePort
    const doc = buildTestWebDocument()

    doc.onRuntimeOpfsBrokerMessage(brokerPort, {
      data: {
        from: 'runtime-worker-1',
        openOpfsWorker: { requestId: 'runtime-opfs-2' },
      },
    } as MessageEvent)

    const initCall = workers[0].postMessage.mock.calls[0]
    if (!initCall) {
      throw new Error('expected an OPFS initPort postMessage')
    }
    const [readyPort] = initCall[1] as [MessagePort]
    readyPort.postMessage({ opfsWorkerReady: true })

    await vi.waitFor(() => {
      expect(workers[0].terminate).toHaveBeenCalledOnce()
    })
    expect(doc.opfsWorkers.has('runtime-worker-1')).toBe(false)
    const labels = (globalThis.__swStartupMarks ?? []).map((mark) => mark.label)
    expect(labels).not.toContain('runtime.opfs-bridge-ready')
  })

  it('rejects OPFS worker startup on messageerror before ready', async () => {
    vi.useFakeTimers()
    const workers = installFakeDedicatedWorker()
    const requesterPort = {
      postMessage: vi.fn(),
    } as unknown as MessagePort
    const doc = buildTestWebDocument()
    doc.webWorkers = {
      'worker-1': buildTestWorker(requesterPort),
    }

    doc.onWebDocumentClientMessage({
      data: {
        from: 'worker-1',
        openOpfsWorker: { requestId: 'opfs-messageerror' },
      },
    } as MessageEvent)

    expect(workers).toHaveLength(1)
    workers[0].dispatchEvent(new MessageEvent('messageerror'))
    await Promise.resolve()
    await Promise.resolve()

    expect(workers[0].terminate).toHaveBeenCalledOnce()
    expect(doc.opfsWorkers.has('worker-1')).toBe(false)
    expect(requesterPort.postMessage).toHaveBeenCalledWith({
      from: 'document-1',
      openOpfsWorkerAck: {
        from: 'document-1',
        requestId: 'opfs-messageerror',
        error: expect.stringContaining('failed to start'),
      },
    })
  })

  it('includes generation state and failure classification in status snapshots', async () => {
    const doc = buildTestWebDocument()
    const worker = buildTestWorker()
    worker.generation = 'generation-a'
    worker.setGenerationState(
      WebWorkerGenerationState.TERMINAL_FAILURE,
      'fatal wasm exit',
    )
    doc.webWorkers = {
      'worker-1': worker,
    }

    await expect(doc.buildWebDocumentStatusSnapshot()).resolves.toMatchObject({
      webWorkers: [
        {
          id: 'worker-1',
          failed: true,
          failureReason: 'fatal wasm exit',
          generationState: WebWorkerGenerationState.TERMINAL_FAILURE,
          generation: 'generation-a',
        },
      ],
    })
  })
})

describe('WebDocument SAB pair broker', () => {
  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('allocates pair buffers only for explicit pair-open requests', () => {
    const doc = buildTestWebDocument()
    const sourcePostMessage = vi.fn()
    const targetPostMessage = vi.fn()
    doc.webWorkers = {
      'worker-a': {
        port: {
          postMessage: sourcePostMessage,
        } as unknown as MessagePort,
      },
      'worker-b': {
        port: {
          postMessage: targetPostMessage,
        } as unknown as MessagePort,
      },
    }

    doc.onWebDocumentClientMessage({
      data: {
        from: 'worker-a',
        openSabPair: {
          requestId: 'request-1',
          targetWorkerId: 'worker-b',
        },
      },
    } as MessageEvent)

    expect(targetPostMessage).toHaveBeenCalledOnce()
    expect(sourcePostMessage).toHaveBeenCalledOnce()

    const targetMessage = targetPostMessage.mock
      .calls[0][0] as WebDocumentToClient
    const sourceMessage = sourcePostMessage.mock
      .calls[0][0] as WebDocumentToClient
    const targetEndpoint = targetMessage.sabPairEndpoint
    const sourceEndpoint = sourceMessage.openSabPairAck?.endpoint

    expect(sourceMessage.openSabPairAck).toMatchObject({
      from: 'document-1',
      requestId: 'request-1',
    })
    expect(sourceEndpoint).toMatchObject({
      pairId: 'sab-pair-1',
      localWorkerId: 'worker-a',
      remoteWorkerId: 'worker-b',
      mtuBytes: 32 * 1024,
    })
    expect(targetEndpoint).toMatchObject({
      pairId: 'sab-pair-1',
      localWorkerId: 'worker-b',
      remoteWorkerId: 'worker-a',
      mtuBytes: 32 * 1024,
    })
    expect(sourceEndpoint?.txSab).toBe(targetEndpoint?.rxSab)
    expect(sourceEndpoint?.rxSab).toBe(targetEndpoint?.txSab)

    const brokerSnapshot = doc.sabPairBroker.snapshot()
    expect(brokerSnapshot).toEqual([
      {
        pairId: 'sab-pair-1',
        key: JSON.stringify(['worker-a', 'worker-b', 'sab-pair-1']),
        workerAId: 'worker-a',
        workerBId: 'worker-b',
        state: 'open',
      },
    ])
  })

  it('does not allocate pair metadata for worker startup readiness', () => {
    const doc = buildTestWebDocument()
    const close = vi.fn()
    doc.webWorkers = {
      'worker-a': buildTestWorker({
        close,
      } as unknown as MessagePort),
    }

    doc.onWebWorkerMessage('worker-a', {
      data: {
        from: 'worker-a',
        ready: true,
      },
    } as MessageEvent)

    expect(doc.webWorkers['worker-a']).toMatchObject({ ready: true })
    expect(doc.sabPairBroker.snapshot()).toEqual([])
    expect(doc.notifyWebWorkerUpdated).toHaveBeenCalledWith(
      'worker-a',
      false,
      false,
      true,
      undefined,
      WebWorkerGenerationState.RUNNING,
      '',
    )
  })

  it('returns pair-open errors without retaining metadata', () => {
    const doc = buildTestWebDocument()
    const sourcePostMessage = vi.fn()
    doc.webWorkers = {
      'worker-a': {
        port: {
          postMessage: sourcePostMessage,
        } as unknown as MessagePort,
      },
    }

    doc.onWebDocumentClientMessage({
      data: {
        from: 'worker-a',
        openSabPair: {
          requestId: 'request-1',
          targetWorkerId: 'worker-missing',
        },
      },
    } as MessageEvent)

    expect(sourcePostMessage).toHaveBeenCalledWith({
      from: 'document-1',
      openSabPairAck: {
        from: 'document-1',
        requestId: 'request-1',
        error: 'target worker not found: worker-missing',
      },
    })
    expect(doc.sabPairBroker.snapshot()).toEqual([])
  })

  it('cleans pair metadata when endpoint delivery fails or closes', () => {
    const doc = buildTestWebDocument()
    const sourcePostMessage = vi.fn()
    const targetPostMessage = vi.fn()
    targetPostMessage.mockImplementationOnce(() => {
      throw new Error('target closed')
    })
    doc.webWorkers = {
      'worker-a': {
        port: {
          postMessage: sourcePostMessage,
        } as unknown as MessagePort,
      },
      'worker-b': {
        port: {
          postMessage: targetPostMessage,
        } as unknown as MessagePort,
      },
    }

    doc.onWebDocumentClientMessage({
      data: {
        from: 'worker-a',
        openSabPair: {
          requestId: 'request-1',
          targetWorkerId: 'worker-b',
        },
      },
    } as MessageEvent)

    expect(sourcePostMessage).toHaveBeenCalledWith({
      from: 'document-1',
      openSabPairAck: {
        from: 'document-1',
        requestId: 'request-1',
        error: 'target closed',
      },
    })
    expect(doc.sabPairBroker.snapshot()).toEqual([])

    doc.onWebDocumentClientMessage({
      data: {
        from: 'worker-a',
        openSabPair: {
          requestId: 'request-2',
          targetWorkerId: 'worker-b',
        },
      },
    } as MessageEvent)
    expect(doc.sabPairBroker.snapshot()).toHaveLength(1)

    doc.onWebDocumentClientMessage({
      data: {
        from: 'worker-b',
        closeSabPair: {
          pairId: 'sab-pair-2',
        },
      },
    } as MessageEvent)
    expect(doc.sabPairBroker.snapshot()).toEqual([])
    expect(sourcePostMessage).toHaveBeenLastCalledWith({
      from: 'document-1',
      sabPairClosed: {
        pairId: 'sab-pair-2',
        reason: 'stream closed',
      },
    })
  })

  it('notifies peer workers when closing pairs for a worker lifecycle event', () => {
    const doc = buildTestWebDocument()
    const sourcePostMessage = vi.fn()
    const targetPostMessage = vi.fn()
    doc.webWorkers = {
      'worker-a': {
        port: {
          postMessage: sourcePostMessage,
          close: vi.fn(),
        } as unknown as MessagePort,
      },
      'worker-b': buildTestWorker({
        postMessage: targetPostMessage,
        close: vi.fn(),
      } as unknown as MessagePort),
    }
    doc.webWorkers['worker-b'].ready = true

    doc.onWebDocumentClientMessage({
      data: {
        from: 'worker-a',
        openSabPair: {
          requestId: 'request-1',
          targetWorkerId: 'worker-b',
        },
      },
    } as MessageEvent)
    expect(doc.sabPairBroker.snapshot()).toHaveLength(1)

    doc.onWebWorkerMessage('worker-b', {
      data: {
        from: 'worker-b',
        close: true,
      },
    } as MessageEvent)

    expect(doc.sabPairBroker.snapshot()).toEqual([])
    expect(sourcePostMessage).toHaveBeenLastCalledWith({
      from: 'document-1',
      sabPairClosed: {
        pairId: 'sab-pair-1',
        reason: 'worker closed',
      },
    })
  })

  it('marks worker close with a failure reason as failed', () => {
    const doc = buildTestWebDocument()
    const close = vi.fn()
    doc.webWorkers = {
      'worker-a': buildTestWorker({
        close,
      } as unknown as MessagePort),
    }
    doc.webWorkers['worker-a'].ready = true

    doc.onWebWorkerMessage('worker-a', {
      data: {
        from: 'worker-a',
        close: true,
        failureReason: 'fatal wasm exit',
      },
    } as MessageEvent)

    expect(doc.webWorkers['worker-a']).toBeUndefined()
    expect(close).toHaveBeenCalledOnce()
    expect(doc.notifyWebWorkerUpdated).toHaveBeenCalledWith(
      'worker-a',
      true,
      false,
      true,
      'fatal wasm exit',
      WebWorkerGenerationState.TERMINAL_FAILURE,
      '',
    )
  })
})
