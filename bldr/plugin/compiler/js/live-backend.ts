import { pushable } from 'it-pushable'
import {
  Client,
  HandleStreamCtr,
  isAbortError,
  type PacketStream,
} from 'starpc'
import { ESModulesEvaluator, ModuleRunner } from 'vite/module-runner'
import {
  isBackendEntrypointFunc,
  isBackendEntrypointLifecycle,
  type BackendAPI,
  type BackendEntrypointFunc,
} from '@aptre/bldr-sdk'

import { FrontendClient } from '../../../frontend/frontend_srpc.pb.js'
import { ReloadEvent, ReloadRung } from '../../../frontend/frontend.pb.js'
import { ActivationClient } from '../../plugin_srpc.pb.js'
import { createAbortController } from '../../../web/bldr/abort.js'
import { formatReloadEventLine } from '../../../web/bldr/reload-event.js'
import { retryWithAbort } from '../../../web/bldr/retry.js'
import type { BackendBinding } from './compiler.pb.js'

// errorMessage returns the text to report for a thrown value.
function errorMessage(error: unknown): string {
  return error instanceof Error ? error.message : String(error)
}

/** BackendModuleRunnerFactory creates a ModuleRunner for one backend run. */
export type BackendModuleRunnerFactory = (options: {
  invoke: (payload: unknown) => Promise<unknown>
}) => {
  import: (url: string) => Promise<Record<string, unknown>>
  close: () => Promise<void>
  hmrClient?: {
    hotCallbacksMap?: Map<string, unknown>
    hotModulesMap?: Map<string, unknown>
    notifyListeners?: (event: string, data: unknown) => Promise<void>
  }
  onMessage?: (payload: unknown) => Promise<void> | void
}

interface ActiveRun {
  controller: AbortController
  done: Promise<void>
  runner: ReturnType<BackendModuleRunnerFactory>
  hasActivation: boolean
}

// RestartRequest is the edit that a restart answers.
interface RestartRequest {
  savedFile: string
  cause: string
  startedAt: number
}

interface ViteHotPayload {
  type?: string
  path?: string
  updates?: Array<{ type?: string; path?: string; acceptedPath?: string }>
  err?: { message?: string; id?: string }
}

/**
 * ensureQuickJSURLShim installs a minimal globalThis.URL constructor when
 * running in QuickJS, which lacks WHATWG URL needed by vite/module-runner's
 * pathToFileURL helper.
 */
export function ensureQuickJSURLShim(): void {
  const g = globalThis as { URL?: unknown }
  if (typeof g.URL !== 'undefined') return
  g.URL = class MinimalURL {
    href: string
    constructor(input: string, base?: string) {
      this.href = base
        ? `${base.replace(/\/+$/, '')}/${input.replace(/^\/+/, '')}`
        : input
    }
    toString(): string {
      return this.href
    }
  }
}

function isQuickJSRuntime(): boolean {
  return 'std' in globalThis
}

function defaultFrontendServiceID(): string {
  return isQuickJSRuntime()
    ? 'bldr.frontend.Frontend'
    : 'devtool/bldr.frontend.Frontend'
}

function createPacketStreamPair(): [PacketStream, PacketStream] {
  const cToS = pushable<Uint8Array>({ objectMode: true })
  const sToC = pushable<Uint8Array>({ objectMode: true })
  const clientSide: PacketStream = {
    source: sToC,
    sink: async (source) => {
      try {
        for await (const pkt of source) cToS.push(pkt)
      } finally {
        cToS.end()
      }
    },
    close: async () => {
      cToS.end()
      sToC.end()
    },
    abort: (err: Error) => {
      cToS.end(err)
      sToC.end(err)
    },
  }
  const serverSide: PacketStream = {
    source: cToS,
    sink: async (source) => {
      try {
        for await (const pkt of source) sToC.push(pkt)
      } finally {
        sToC.end()
      }
    },
    close: async () => {
      cToS.end()
      sToC.end()
    },
    abort: (err: Error) => {
      cToS.end(err)
      sToC.end(err)
    },
  }
  return [clientSide, serverSide]
}

// newActivationClient returns a client of the Activation service that the run
// behind streamCtr serves.
function newActivationClient(streamCtr: HandleStreamCtr): ActivationClient {
  return new ActivationClient(
    new Client(async () => {
      const [clientSide, serverSide] = createPacketStreamPair()
      void streamCtr.handleStreamFunc(serverSide)
      return clientSide
    }),
  )
}

async function probeActivation(
  streamCtr: HandleStreamCtr,
  signal: AbortSignal,
): Promise<boolean> {
  if (!streamCtr.value) return false
  try {
    await newActivationClient(streamCtr).Check({}, signal)
    return true
  } catch {
    return false
  }
}

function createDefaultRunner(options: {
  invoke: (payload: unknown) => Promise<unknown>
}): ReturnType<BackendModuleRunnerFactory> {
  ensureQuickJSURLShim()
  let deliver: ((payload: unknown) => void) | undefined
  const runner = new ModuleRunner(
    {
      sourcemapInterceptor: false,
      hmr: true,
      transport: {
        invoke: (payload) =>
          options.invoke(payload) as Promise<{ result: unknown }>,
        connect({ onMessage }) {
          deliver = (payload) => {
            onMessage(payload as Parameters<typeof onMessage>[0])
          }
        },
        send() {
          // Backend runner messages are handled through invoke/watch.
        },
      },
    },
    new ESModulesEvaluator(),
  )
  return {
    import: (url: string) => runner.import(url),
    close: () => runner.close(),
    hmrClient:
      runner.hmrClient as ReturnType<BackendModuleRunnerFactory>['hmrClient'],
    onMessage: (payload: unknown) => {
      deliver?.(payload)
    },
  }
}

// candidateBackendAPI returns the API for a run that starts beside the active
// one. The run serves its streams through streamCtr and learns that it is
// prepared, so it waits for its activation.
function candidateBackendAPI(
  backendAPI: BackendAPI,
  streamCtr: HandleStreamCtr,
  runId: number,
): BackendAPI {
  const { pluginHost } = backendAPI
  return {
    ...backendAPI,
    handleStreamCtr: streamCtr,
    pluginHost: {
      ...pluginHost,
      GetPluginInfo: async (req, sig) => {
        const info = await pluginHost.GetPluginInfo(req, sig)
        return {
          ...info,
          prepared: true,
          instanceKey: `${info.instanceKey || 'live'}:run-${runId}`,
        }
      },
    },
  }
}

export interface StartLiveBackendOptions {
  binding: BackendBinding
  importName?: string
  backendAPI: BackendAPI
  abortSignal: AbortSignal
  onFailure?: (error: unknown) => void
  frontendClient?: Pick<FrontendClient, 'Watch' | 'Send' | 'Invoke'>
  createRunner?: BackendModuleRunnerFactory
}

/**
 * startLiveBackendEntrypoint loads a backend entrypoint from the project's
 * Vite backend environment using Vite's ModuleRunner, applies B1 in-place
 * module accepts when registered, and performs B2 run restarts (with
 * overlapping prepared activation for SDK plugins) on unaccepted backend edits.
 */
export async function startLiveBackendEntrypoint(
  options: StartLiveBackendOptions,
): Promise<void> {
  const {
    binding,
    backendAPI,
    abortSignal,
    onFailure = () => {},
    createRunner = createDefaultRunner,
  } = options
  const entrypoint = binding.entrypoint ?? ''
  if (!entrypoint) {
    throw new Error('Live backend binding has no entrypoint path')
  }
  const pluginId =
    binding.pluginId || backendAPI.startInfo.pluginId || entrypoint
  const importName = options.importName || 'default'
  const moduleUrl = entrypoint.startsWith('/') ? entrypoint : `/${entrypoint}`

  // Connect to the host Frontend RPC service for backend module fetches and HMR.
  const frontendClient =
    options.frontendClient ??
    new FrontendClient(backendAPI.client, {
      service: defaultFrontendServiceID(),
    })

  let currentSessionId = ''
  let lastSequence: bigint | null = null
  let nextRunId = 0
  let activeRun: ActiveRun | null = null
  let restartInFlight: Promise<void> | null = null
  let pendingRestart: RestartRequest | null = null

  const reportReload = (event: ReloadEvent): void => {
    console.info(formatReloadEventLine(event))
    void frontendClient
      .Send(
        {
          sessionId: currentSessionId,
          environment: 'backend',
          reloadEvent: event,
        },
        abortSignal,
      )
      .catch(() => {})
  }

  // Report how the restart that req asked for ended.
  const reportRestart = (
    rung: ReloadRung,
    cause: string,
    req: RestartRequest,
  ): void => {
    reportReload(
      ReloadEvent.create({
        rung,
        cause,
        savedFile: req.savedFile,
        replaced: [pluginId],
        durationMs: BigInt(Math.max(0, Date.now() - req.startedAt)),
        sessionId: currentSessionId,
      }),
    )
  }

  const invokeBackend = async (payload: unknown): Promise<unknown> => {
    const res = await frontendClient.Invoke(
      {
        sessionId: currentSessionId,
        environment: 'backend',
        payload: JSON.stringify(payload),
      },
      abortSignal,
    )
    return JSON.parse(res.payload || '{"result":null}')
  }

  // Load the entrypoint function from the backend's current modules.
  const loadEntrypoint = async (runner: ActiveRun['runner']) => {
    const mod = await runner.import(moduleUrl)
    const modFunc = mod[importName]
    if (!isBackendEntrypointFunc(modFunc)) {
      throw new Error(
        `Backend entrypoint function '${importName}' not found in live module: ${moduleUrl}`,
      )
    }
    return modFunc
  }

  // Call the entrypoint and wait for its startup. The returned promise settles
  // when the run ends. A run that fails to start may reject it with nobody
  // waiting, so mark it handled here.
  const startEntrypoint = async (
    modFunc: BackendEntrypointFunc,
    api: BackendAPI,
    signal: AbortSignal,
  ): Promise<{ done: Promise<void> }> => {
    const result = modFunc(api, signal)
    const lifecycle = isBackendEntrypointLifecycle(result)
    const done = Promise.resolve(lifecycle ? result.done : result)
    done.catch(() => {})
    if (lifecycle) await result.startup
    return { done }
  }

  // Make run the active one, and report a failure that ends it later.
  const serveRun = (run: ActiveRun): void => {
    activeRun = run
    run.done.catch((error: unknown) => {
      const stopped = abortSignal.aborted || run.controller.signal.aborted
      if (stopped || isAbortError(error)) return
      onFailure(error)
    })
  }

  // Launch one backend run. The initial run has no req and throws its error. A
  // restart reports its result instead. It overlaps the previous run for SDK
  // plugins that support prepared activation, so viewers stay mounted, and
  // stops the previous run first for other backends.
  const launchRun = async (
    runId: number,
    req?: RestartRequest,
  ): Promise<void> => {
    const runner = createRunner({ invoke: invokeBackend })
    const controller = createAbortController()
    const signal = AbortSignal.any([abortSignal, controller.signal])

    try {
      const modFunc = await loadEntrypoint(runner)
      const prevRun = activeRun
      if (prevRun?.hasActivation) {
        // Activate the candidate beside the previous run, then retire that one.
        const streamCtr = new HandleStreamCtr()
        const api = candidateBackendAPI(backendAPI, streamCtr, runId)
        const { done } = await startEntrypoint(modFunc, api, signal)
        await newActivationClient(streamCtr).Activate({}, signal)
        if (streamCtr.value) {
          backendAPI.handleStreamCtr.set(streamCtr.value)
        }
        serveRun({ controller, done, runner, hasActivation: true })
        prevRun.controller.abort()
        await prevRun.runner.close().catch(() => {})
      } else {
        // Stop the previous run before the replacement starts.
        if (prevRun) {
          prevRun.controller.abort()
          await prevRun.done.catch(() => {})
          await prevRun.runner.close().catch(() => {})
        }
        const { done } = await startEntrypoint(modFunc, backendAPI, signal)
        const hasActivation = await probeActivation(
          backendAPI.handleStreamCtr,
          signal,
        )
        serveRun({ controller, done, runner, hasActivation })
      }
    } catch (error) {
      controller.abort()
      await runner.close().catch(() => {})
      if (!req) throw error
      reportRestart(ReloadRung.ERROR, errorMessage(error), req)
      return
    }
    if (req) reportRestart(ReloadRung.B2, req.cause, req)
  }

  const scheduleRestart = (savedFile: string, cause: string): void => {
    const req: RestartRequest = { savedFile, cause, startedAt: Date.now() }
    if (restartInFlight) {
      pendingRestart = req
      return
    }
    const run = async (current: RestartRequest) => {
      try {
        nextRunId++
        await launchRun(nextRunId, current)
      } finally {
        const next = pendingRestart
        pendingRestart = null
        if (next && !abortSignal.aborted) {
          restartInFlight = run(next)
        } else {
          restartInFlight = null
        }
      }
    }
    restartInFlight = run(req)
  }

  // Start the initial backend run before watching for live backend updates.
  await launchRun(0)

  // Clean up the active runner when the plugin worker stops.
  abortSignal.addEventListener(
    'abort',
    () => {
      activeRun?.controller.abort()
      void activeRun?.runner.close().catch(() => {})
    },
    { once: true },
  )

  // Watch the backend Vite environment for B1 accepts, B2 restarts, and errors.
  void retryWithAbort(
    abortSignal,
    async (signal) => {
      for await (const event of frontendClient.Watch(
        { environment: 'backend' },
        signal,
      )) {
        if (event.session?.id) {
          const prev = currentSessionId
          const seq = event.sequence ?? 0n
          currentSessionId = event.session.id
          if (prev && prev !== currentSessionId) {
            lastSequence = seq
            scheduleRestart(entrypoint, 'new compiler session')
          } else if (
            prev &&
            prev === currentSessionId &&
            lastSequence !== null &&
            seq !== lastSequence
          ) {
            lastSequence = seq
            scheduleRestart(entrypoint, 'lost updates')
          } else {
            lastSequence = seq
          }
          continue
        }
        if (event.sequence !== undefined) {
          if (lastSequence !== null && event.sequence !== lastSequence + 1n) {
            lastSequence = event.sequence
            scheduleRestart(entrypoint, 'lost updates')
            continue
          }
          lastSequence = event.sequence
        }
        if (!event.payload) continue
        const msg = JSON.parse(event.payload) as ViteHotPayload
        if (msg.type === 'error') {
          reportReload(
            ReloadEvent.create({
              rung: ReloadRung.ERROR,
              cause: msg.err?.message || 'backend transform error',
              savedFile: msg.err?.id || entrypoint,
              replaced: [pluginId],
              durationMs: 0n,
              sequence: event.sequence,
              sessionId: currentSessionId,
            }),
          )
          continue
        }
        if (msg.type === 'full-reload') {
          const savedFile = msg.path || entrypoint
          scheduleRestart(savedFile, `unaccepted update in ${savedFile}`)
          continue
        }
        if (msg.type === 'update' && msg.updates && msg.updates.length > 0) {
          const runner = activeRun?.runner
          const callbacks = runner?.hmrClient?.hotCallbacksMap
          const allAccepted =
            Boolean(callbacks) &&
            msg.updates.every(
              (u) => u.acceptedPath && callbacks!.has(u.acceptedPath),
            )
          if (allAccepted && runner?.onMessage) {
            const startedAt = Date.now()
            await runner.onMessage(msg)
            const savedFile = msg.updates[0]?.path || entrypoint
            reportReload(
              ReloadEvent.create({
                rung: ReloadRung.B1,
                cause: 'module accept',
                savedFile,
                replaced: msg.updates.map(
                  (u) => u.acceptedPath || u.path || '',
                ),
                durationMs: BigInt(Math.max(0, Date.now() - startedAt)),
                sequence: event.sequence,
                sessionId: currentSessionId,
              }),
            )
          } else {
            const savedFile = msg.updates[0]?.path || entrypoint
            scheduleRestart(savedFile, `unaccepted update in ${savedFile}`)
          }
        }
      }
    },
    {
      errorCb: (error) => {
        if (abortSignal.aborted || isAbortError(error)) return
        console.debug('Live backend watch reconnecting:', error)
      },
    },
  )
}
