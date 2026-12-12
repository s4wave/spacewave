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
} from '@aptre/bldr-sdk'

import { FrontendClient } from '../../../frontend/frontend_srpc.pb.js'
import { ReloadEvent, ReloadRung } from '../../../frontend/frontend.pb.js'
import { ActivationClient } from '../../plugin_srpc.pb.js'
import { createAbortController } from '../../../web/bldr/abort.js'
import { formatReloadEventLine } from '../../../web/bldr/reload-event.js'
import { retryWithAbort } from '../../../web/bldr/retry.js'
import type { BackendBinding } from './compiler.pb.js'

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
  id: number
  controller: AbortController
  done: Promise<void>
  runner: ReturnType<BackendModuleRunnerFactory>
  hasActivation: boolean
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

async function probeActivation(
  streamCtr: HandleStreamCtr,
  signal: AbortSignal,
): Promise<boolean> {
  if (!streamCtr.value) return false
  try {
    const client = new Client(async () => {
      const [clientSide, serverSide] = createPacketStreamPair()
      void streamCtr.handleStreamFunc(serverSide)
      return clientSide
    })
    await new ActivationClient(client).Check({}, signal)
    return true
  } catch {
    return false
  }
}

async function activateCandidate(
  streamCtr: HandleStreamCtr,
  signal: AbortSignal,
): Promise<void> {
  const client = new Client(async () => {
    const [clientSide, serverSide] = createPacketStreamPair()
    void streamCtr.handleStreamFunc(serverSide)
    return clientSide
  })
  await new ActivationClient(client).Activate({}, signal)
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
  let pendingRestart: {
    savedFile: string
    cause: string
    startedAt: number
  } | null = null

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

  // Launch one backend run. Initial runs use backendAPI directly; restarts
  // overlap for SDK plugins that support prepared activation so viewers stay
  // mounted continuously, and stop-then-start for non-SDK backends.
  const launchRun = async (
    runId: number,
    meta?: { savedFile: string; cause: string; startedAt: number },
  ): Promise<void> => {
    const runner = createRunner({ invoke: invokeBackend })
    let mod: Record<string, unknown>
    try {
      mod = (await runner.import(moduleUrl)) as Record<string, unknown>
    } catch (error) {
      await runner.close().catch(() => {})
      if (runId === 0) throw error
      reportReload(
        ReloadEvent.create({
          rung: ReloadRung.ERROR,
          cause: error instanceof Error ? error.message : String(error),
          savedFile: meta?.savedFile || entrypoint,
          replaced: [pluginId],
          durationMs: BigInt(
            Math.max(0, Date.now() - (meta?.startedAt ?? Date.now())),
          ),
          sessionId: currentSessionId,
        }),
      )
      return
    }

    const modFunc = mod[importName]
    if (!isBackendEntrypointFunc(modFunc)) {
      await runner.close().catch(() => {})
      const err = new Error(
        `Backend entrypoint function '${importName}' not found in live module: ${moduleUrl}`,
      )
      if (runId === 0) throw err
      reportReload(
        ReloadEvent.create({
          rung: ReloadRung.ERROR,
          cause: err.message,
          savedFile: meta?.savedFile || entrypoint,
          replaced: [pluginId],
          durationMs: BigInt(
            Math.max(0, Date.now() - (meta?.startedAt ?? Date.now())),
          ),
          sessionId: currentSessionId,
        }),
      )
      return
    }

    const prevRun = activeRun
    const runController = createAbortController()
    const runSignal = AbortSignal.any([abortSignal, runController.signal])

    // Initial run: execute directly on backendAPI.
    if (runId === 0 || !prevRun) {
      const result = modFunc(backendAPI, runSignal)
      const done = isBackendEntrypointLifecycle(result)
        ? Promise.resolve(result.done)
        : Promise.resolve(result)
      if (isBackendEntrypointLifecycle(result)) {
        await result.startup
      }
      const hasActivation = await probeActivation(
        backendAPI.handleStreamCtr,
        runSignal,
      )
      activeRun = {
        id: runId,
        controller: runController,
        done,
        runner,
        hasActivation,
      }
      done.catch((error: unknown) => {
        if (runSignal.aborted || isAbortError(error)) return
        onFailure(error)
      })
      return
    }

    // Restart with prepared overlapping activation for SDK viewer plugins.
    if (prevRun.hasActivation) {
      const candidateStreamCtr = new HandleStreamCtr()
      const basePluginHost = backendAPI.pluginHost
      const candidateAPI: BackendAPI = {
        ...backendAPI,
        handleStreamCtr: candidateStreamCtr,
        pluginHost: {
          ...basePluginHost,
          GetPluginInfo: async (req, sig) => {
            const info = await basePluginHost.GetPluginInfo(req, sig)
            return {
              ...info,
              prepared: true,
              instanceKey: `${info.instanceKey || 'live'}:run-${runId}`,
            }
          },
        },
      }
      try {
        const result = modFunc(candidateAPI, runSignal)
        const done = isBackendEntrypointLifecycle(result)
          ? Promise.resolve(result.done)
          : Promise.resolve(result)
        if (isBackendEntrypointLifecycle(result)) {
          await result.startup
        }
        await activateCandidate(candidateStreamCtr, runSignal)
        if (candidateStreamCtr.value) {
          backendAPI.handleStreamCtr.set(candidateStreamCtr.value)
        }
        activeRun = {
          id: runId,
          controller: runController,
          done,
          runner,
          hasActivation: true,
        }
        done.catch((error: unknown) => {
          if (runSignal.aborted || isAbortError(error)) return
          onFailure(error)
        })
        prevRun.controller.abort()
        await prevRun.runner.close().catch(() => {})
        reportReload(
          ReloadEvent.create({
            rung: ReloadRung.B2,
            cause: meta?.cause || `unaccepted update in ${entrypoint}`,
            savedFile: meta?.savedFile || entrypoint,
            replaced: [pluginId],
            durationMs: BigInt(
              Math.max(0, Date.now() - (meta?.startedAt ?? Date.now())),
            ),
            sessionId: currentSessionId,
          }),
        )
      } catch (error) {
        // Candidate failed before activation; keep the previous run serving.
        runController.abort()
        await runner.close().catch(() => {})
        reportReload(
          ReloadEvent.create({
            rung: ReloadRung.ERROR,
            cause: error instanceof Error ? error.message : String(error),
            savedFile: meta?.savedFile || entrypoint,
            replaced: [pluginId],
            durationMs: BigInt(
              Math.max(0, Date.now() - (meta?.startedAt ?? Date.now())),
            ),
            sessionId: currentSessionId,
          }),
        )
      }
      return
    }

    // Non-SDK backend: stop the previous run before starting the replacement.
    prevRun.controller.abort()
    await prevRun.done.catch(() => {})
    await prevRun.runner.close().catch(() => {})
    try {
      const result = modFunc(backendAPI, runSignal)
      const done = isBackendEntrypointLifecycle(result)
        ? Promise.resolve(result.done)
        : Promise.resolve(result)
      if (isBackendEntrypointLifecycle(result)) {
        await result.startup
      }
      const hasActivation = await probeActivation(
        backendAPI.handleStreamCtr,
        runSignal,
      )
      activeRun = {
        id: runId,
        controller: runController,
        done,
        runner,
        hasActivation,
      }
      done.catch((error: unknown) => {
        if (runSignal.aborted || isAbortError(error)) return
        onFailure(error)
      })
      reportReload(
        ReloadEvent.create({
          rung: ReloadRung.B2,
          cause: meta?.cause || `unaccepted update in ${entrypoint}`,
          savedFile: meta?.savedFile || entrypoint,
          replaced: [pluginId],
          durationMs: BigInt(
            Math.max(0, Date.now() - (meta?.startedAt ?? Date.now())),
          ),
          sessionId: currentSessionId,
        }),
      )
    } catch (error) {
      runController.abort()
      await runner.close().catch(() => {})
      reportReload(
        ReloadEvent.create({
          rung: ReloadRung.ERROR,
          cause: error instanceof Error ? error.message : String(error),
          savedFile: meta?.savedFile || entrypoint,
          replaced: [pluginId],
          durationMs: BigInt(
            Math.max(0, Date.now() - (meta?.startedAt ?? Date.now())),
          ),
          sessionId: currentSessionId,
        }),
      )
    }
  }

  const scheduleRestart = (savedFile: string, cause: string): void => {
    const req = { savedFile, cause, startedAt: Date.now() }
    if (restartInFlight) {
      pendingRestart = req
      return
    }
    const run = async (current: {
      savedFile: string
      cause: string
      startedAt: number
    }) => {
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
