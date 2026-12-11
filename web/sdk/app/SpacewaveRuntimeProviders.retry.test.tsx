import { act, cleanup, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

// harness holds the fake WebDocument and ResourceService the providers use.
const harness = vi.hoisted(() => {
  type StatusListener = (status: unknown) => void
  const state = {
    listeners: new Set<StatusListener>(),
    coreReady: false,
    calls: [] as AbortSignal[],
    bldrContext: null as unknown,
  }
  return state
})

vi.mock('@aptre/bldr-react', () => ({
  useBldrContext: () => harness.bldrContext,
}))

vi.mock('@aptre/bldr-sdk/resource/resource_srpc.pb.js', () => ({
  ResourceServiceServiceName: 'resource.ResourceService',
  // ResourceServiceClient answers ResourceClient streams from the harness:
  // the stream initializes only while the core plugin is ready.
  ResourceServiceClient: class ResourceServiceClient {
    ResourceClient(_requests: unknown, signal?: AbortSignal) {
      harness.calls.push(signal!)
      const ready = harness.coreReady
      return (async function* () {
        if (ready) {
          yield {
            body: {
              case: 'init' as const,
              value: { clientHandleId: 1, rootResourceId: 1 },
            },
          }
        }
        await new Promise<void>((resolve) => {
          if (signal?.aborted) resolve()
          signal?.addEventListener('abort', () => resolve(), { once: true })
        })
      })()
    }
    ResourceRpc() {
      throw new Error('unused')
    }
    ResourceAttach() {
      throw new Error('unused')
    }
  },
}))

vi.mock('@s4wave/web/hooks/useViewerRegistry.js', () => ({
  ViewerRegistryProvider: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
}))

vi.mock('@s4wave/web/configtype/ConfigTypeRegistryContext.js', () => ({
  ConfigTypeRegistryProvider: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
}))

vi.mock('@s4wave/web/ui/FloatingWindow.js', () => ({
  FloatingWindowManagerProvider: ({
    children,
  }: {
    children: React.ReactNode
  }) => <>{children}</>,
}))

vi.mock('@s4wave/web/devtools/index.js', () => ({
  ResourceDevToolsProvider: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
  StateDevToolsProvider: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
}))

vi.mock('@s4wave/web/state/index.js', () => ({
  atom: () => ({}),
  StateNamespaceProvider: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
}))

vi.mock('@s4wave/web/command/index.js', () => ({
  CommandProvider: ({ children }: { children: React.ReactNode }) => (
    <>{children}</>
  ),
}))

vi.mock('@s4wave/web/ui/loading/LoadingScreen.js', () => ({
  LoadingScreen: ({ view }: { view: { title: string } }) => (
    <h1>{view.title}</h1>
  ),
}))

vi.mock('@s4wave/web/ui/ErrorState.js', () => ({
  ErrorState: ({
    title,
    message,
    onRetry,
  }: {
    title: string
    message?: string
    onRetry?: () => void
  }) => (
    <div>
      <h1>{title}</h1>
      <p>{message}</p>
      <button type="button" onClick={onRetry}>
        Retry
      </button>
    </div>
  ),
}))

import { SpacewaveRuntimeProviders } from './SpacewaveRuntimeProviders.js'

// emitWorkers emits a WebDocument status snapshot with the given workers.
function emitWorkers(
  workers: Array<{ id: string; ready: boolean; generation?: string }>,
) {
  act(() => {
    for (const listener of harness.listeners) {
      listener({ snapshot: true, webWorkers: workers })
    }
  })
}

// coreRunning reports the core plugin worker running at generation.
function coreRunning(generation = 'g1') {
  harness.coreReady = true
  emitWorkers([{ id: 'plugin/spacewave-core', ready: true, generation }])
}

// settle advances fake time and flushes the resulting React updates.
async function settle(ms = 0) {
  for (let i = 0; i < 5; i++) {
    await act(async () => {
      await vi.advanceTimersByTimeAsync(i === 0 ? ms : 0)
    })
  }
}

// renderRuntime renders the default Bldr runtime with a ready marker child.
function renderRuntime() {
  return render(
    <SpacewaveRuntimeProviders staticViewers={[]} staticConfigTypes={[]}>
      <div>connected</div>
    </SpacewaveRuntimeProviders>,
  )
}

// timeoutMessage is the root error after one ResourceClient init timeout.
const timeoutMessage =
  'Failed to initialize client connection: ResourceClient stream did not initialize before timeout'

describe('SpacewaveRuntimeProviders root connection recovery', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    harness.listeners.clear()
    harness.coreReady = false
    harness.calls.length = 0
    harness.bldrContext = {
      webView: { getUuid: () => 'web-view-1' },
      webDocument: {
        buildWebViewHostOpenStream: () => async () => {
          throw new Error('unused transport')
        },
        on: (_event: string, listener: (status: unknown) => void) => {
          harness.listeners.add(listener)
        },
        removeListener: (
          _event: string,
          listener: (status: unknown) => void,
        ) => {
          harness.listeners.delete(listener)
        },
        webStatusStream: {
          snapshot: Promise.resolve({ snapshot: true, webWorkers: [] }),
        },
      },
    }
  })

  afterEach(() => {
    cleanup()
    vi.useRealTimers()
  })

  it('retries the timed out root connection when the core plugin runs', async () => {
    // Render while the core plugin is still starting.
    renderRuntime()
    await settle()
    expect(screen.getByText('Starting Spacewave')).toBeDefined()
    expect(harness.calls).toHaveLength(1)

    // The first ResourceClient stream times out into the error state.
    await settle(30000)
    expect(screen.getByText('Failed to load')).toBeDefined()
    expect(screen.getByText(timeoutMessage)).toBeDefined()

    // The core plugin reports running and the root reconnects unprompted.
    coreRunning()
    await settle()
    expect(harness.calls).toHaveLength(2)
    expect(screen.getByText('connected')).toBeDefined()
    expect(screen.queryByText('Failed to load')).toBeNull()
  })

  it('retries when the core plugin was already running at the timeout', async () => {
    // The core plugin reports running while the first stream is stuck.
    renderRuntime()
    await settle()
    emitWorkers([{ id: 'plugin/spacewave-core/exec-1', ready: true }])
    await settle()
    expect(harness.calls).toHaveLength(1)

    // The stuck stream times out and the root retries once on its own.
    harness.coreReady = true
    await settle(30000)
    expect(harness.calls).toHaveLength(2)
    expect(screen.getByText('connected')).toBeDefined()
  })

  it('cancels a pending retry and its status subscription on unmount', async () => {
    // Fail the first attempt, then start a retry that never initializes.
    const { unmount } = renderRuntime()
    await settle(30000)
    expect(screen.getByText('Failed to load')).toBeDefined()
    emitWorkers([{ id: 'plugin/spacewave-core', ready: true }])
    await settle()
    expect(harness.calls).toHaveLength(2)
    expect(screen.getByText('Starting Spacewave')).toBeDefined()

    // Unmount aborts the pending stream and drops the status listener.
    unmount()
    await settle()
    expect(harness.calls[1].aborted).toBe(true)
    expect(harness.listeners.size).toBe(0)

    // A later ready report starts nothing.
    coreRunning('g2')
    await settle(60000)
    expect(harness.calls).toHaveLength(2)
  })

  it('does not start duplicate retries for redundant plugin events', async () => {
    // Fail the first attempt while the core plugin starts.
    renderRuntime()
    await settle(30000)
    expect(screen.getByText('Failed to load')).toBeDefined()

    // Repeated ready snapshots in one burst start a single retry.
    coreRunning()
    coreRunning()
    emitWorkers([
      { id: 'plugin/spacewave-core', ready: true, generation: 'g1' },
      { id: 'plugin/other', ready: true },
    ])
    await settle()
    expect(harness.calls).toHaveLength(2)
    expect(screen.getByText('connected')).toBeDefined()

    // Once connected, neither a repeat nor a new worker generation retries.
    coreRunning()
    coreRunning('g2')
    await settle(60000)
    expect(harness.calls).toHaveLength(2)
    expect(screen.getByText('connected')).toBeDefined()
  })

  it('does not retry while the first connection attempt is still pending', async () => {
    // The core plugin reports running while the first stream is connecting.
    renderRuntime()
    await settle()
    coreRunning()
    coreRunning('g2')
    await settle()

    // The pending attempt is left alone; no second stream opens.
    expect(harness.calls).toHaveLength(1)
    expect(screen.getByText('Starting Spacewave')).toBeDefined()
  })

  it('retries once per ready transition when the retry fails again', async () => {
    // Fail the first attempt, then report the core plugin running while its
    // server still cannot initialize the stream.
    renderRuntime()
    await settle(30000)
    emitWorkers([{ id: 'plugin/spacewave-core', ready: true }])
    await settle()
    expect(harness.calls).toHaveLength(2)

    // The automatic retry times out and the error stays without a loop.
    await settle(30000)
    expect(screen.getByText('Failed to load')).toBeDefined()
    await settle(120000)
    expect(harness.calls).toHaveLength(2)

    // A new worker generation becoming ready earns one more attempt.
    coreRunning('g2')
    await settle()
    expect(harness.calls).toHaveLength(3)
    expect(screen.getByText('connected')).toBeDefined()
  })

  it('keeps the manual Retry button working', async () => {
    // Fail the first attempt; the core plugin has not reported running.
    renderRuntime()
    await settle(30000)
    expect(screen.getByText('Failed to load')).toBeDefined()

    // Retry reconnects once the server answers.
    harness.coreReady = true
    act(() => {
      screen.getByRole('button', { name: 'Retry' }).click()
    })
    await settle()
    expect(harness.calls).toHaveLength(2)
    expect(screen.getByText('connected')).toBeDefined()
  })
})
