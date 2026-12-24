import { pushable } from 'it-pushable'
import { createHandler, createMux, HandleStreamCtr, Server } from 'starpc'
import { describe, expect, it, vi } from 'vitest'
import type { BackendAPI } from '@aptre/bldr-sdk'

import {
  Event,
  ReloadEvent,
  ReloadRung,
  SendRequest,
  Session,
} from '../../../frontend/frontend.pb.js'
import { ActivationDefinition } from '../../plugin_srpc.pb.js'
import {
  startLiveBackendEntrypoint,
  type BackendModuleRunnerFactory,
} from './live-backend.js'

function createFakeFrontendClient() {
  const events = pushable<Event>({ objectMode: true })
  const reports: ReloadEvent[] = []
  return {
    events,
    reports,
    client: {
      async *Watch() {
        yield Event.create({
          session: Session.create({ id: 'sess-1', routePrefix: '/b/fe/sess-1/' }),
          sequence: 0n,
        })
        yield* events
      },
      async Send(req: SendRequest) {
        if (req.reloadEvent) reports.push(req.reloadEvent)
        return {}
      },
      async Invoke() {
        return { payload: '{"result":null}' }
      },
    },
  }
}

function createFakeBackendAPI(handleStreamCtr = new HandleStreamCtr()): BackendAPI {
  return {
    startInfo: { pluginId: 'colors', manifestRoot: 'root-1' },
    handleStreamCtr,
    pluginHost: {
      async GetPluginInfo() {
        return {
          pluginId: 'colors',
          prepared: false,
          instanceKey: 'inst-1',
        }
      },
    },
  } as unknown as BackendAPI
}

describe('startLiveBackendEntrypoint', () => {
  it('overlaps SDK prepared activation on B2 restart and keeps old run on candidate error', async () => {
    const abort = new AbortController()
    const fake = createFakeFrontendClient()
    const api = createFakeBackendAPI()
    const timeline: string[] = []
    let version = 1

    const createRunner: BackendModuleRunnerFactory = () => {
      const myVersion = version
      return {
        async import() {
          if (myVersion === 2) {
            throw new Error('syntax error in backend.ts')
          }
          return {
            default: (runApi: BackendAPI, signal: AbortSignal) => {
              let activated = false
              const mux = createMux()
              mux.register(
                createHandler(ActivationDefinition, {
                  Check: async () => ({}),
                  Activate: async () => {
                    if (myVersion === 4) throw new Error('cannot activate')
                    activated = true
                    timeline.push(`activate:${myVersion}`)
                    return {}
                  },
                }),
              )
              const srv = new Server(mux.lookupMethod)
              runApi.handleStreamCtr.set(async (ch) => {
                srv.handlePacketStream(ch)
              })
              const startup = (async () => {
                const info = await runApi.pluginHost.GetPluginInfo({}, signal)
                timeline.push(
                  `start:${myVersion}:prepared=${String(info.prepared)}:key=${info.instanceKey}`,
                )
              })()
              const done = new Promise<void>((resolve, reject) => {
                signal.addEventListener(
                  'abort',
                  () => {
                    timeline.push(`abort:${myVersion}:activated=${String(activated)}`)
                    if (activated) resolve()
                    else reject(new Error('stopped before activation'))
                  },
                  { once: true },
                )
              })
              return { startup, done }
            },
          }
        },
        async close() {},
      }
    }

    await startLiveBackendEntrypoint({
      binding: { entrypoint: 'plugin/colors/backend.ts', pluginId: 'colors' },
      backendAPI: api,
      abortSignal: abort.signal,
      frontendClient: fake.client,
      createRunner,
    })

    expect(timeline).toEqual(['start:1:prepared=false:key=inst-1'])

    // Trigger a broken edit: version 2 throws during import, old run stays active.
    version = 2
    fake.events.push(
      Event.create({
        sequence: 1n,
        payload: JSON.stringify({
          type: 'full-reload',
          path: '/plugin/colors/backend.ts',
        }),
      }),
    )
    await new Promise((r) => setTimeout(r, 30))
    expect(fake.reports.at(-1)?.rung).toBe(ReloadRung.ERROR)
    expect(timeline).toEqual(['start:1:prepared=false:key=inst-1'])

    // Trigger a valid edit: version 3 prepares, activates, then aborts version 1.
    version = 3
    fake.events.push(
      Event.create({
        sequence: 2n,
        payload: JSON.stringify({
          type: 'full-reload',
          path: '/plugin/colors/backend.ts',
        }),
      }),
    )
    await new Promise((r) => setTimeout(r, 30))
    expect(fake.reports.at(-1)?.rung).toBe(ReloadRung.B2)
    expect(timeline).toEqual([
      'start:1:prepared=false:key=inst-1',
      'start:3:prepared=true:key=inst-1:run-2',
      'activate:3',
      'abort:1:activated=false',
    ])

    // Trigger an edit that starts but cannot activate: version 3 keeps serving.
    version = 4
    timeline.length = 0
    fake.events.push(
      Event.create({
        sequence: 3n,
        payload: JSON.stringify({
          type: 'full-reload',
          path: '/plugin/colors/backend.ts',
        }),
      }),
    )
    await vi.waitFor(() =>
      expect(fake.reports.at(-1)?.rung).toBe(ReloadRung.ERROR),
    )
    expect(timeline).toEqual([
      'start:4:prepared=true:key=inst-1:run-3',
      'abort:4:activated=false',
    ])

    abort.abort()
    fake.events.end()
  })

  it('stops non-SDK backend before starting replacement on B2 restart and applies B1 when accepted', async () => {
    const abort = new AbortController()
    const fake = createFakeFrontendClient()
    const api = createFakeBackendAPI()
    const timeline: string[] = []
    let version = 1
    const hotCallbacksMap = new Map<string, unknown>([
      ['/plugin/helper.ts', [() => {}]],
    ])

    const createRunner: BackendModuleRunnerFactory = () => {
      const myVersion = version
      return {
        hmrClient: { hotCallbacksMap },
        onMessage: async () => {
          timeline.push(`b1:${myVersion}`)
        },
        async import() {
          return {
            default: (_runApi: BackendAPI, signal: AbortSignal) => {
              timeline.push(`start:${myVersion}`)
              return new Promise<void>((resolve) => {
                signal.addEventListener(
                  'abort',
                  () => {
                    timeline.push(`abort:${myVersion}`)
                    resolve()
                  },
                  { once: true },
                )
              })
            },
          }
        },
        async close() {},
      }
    }

    await startLiveBackendEntrypoint({
      binding: { entrypoint: 'plugin/plain/backend.ts', pluginId: 'plain' },
      backendAPI: api,
      abortSignal: abort.signal,
      frontendClient: fake.client,
      createRunner,
    })

    // Accepted update stays at B1.
    fake.events.push(
      Event.create({
        sequence: 1n,
        payload: JSON.stringify({
          type: 'update',
          updates: [
            {
              type: 'js-update',
              path: '/plugin/helper.ts',
              acceptedPath: '/plugin/helper.ts',
            },
          ],
        }),
      }),
    )
    await new Promise((r) => setTimeout(r, 30))
    expect(fake.reports.at(-1)?.rung).toBe(ReloadRung.B1)
    expect(timeline).toEqual(['start:1', 'b1:1'])

    // Unaccepted update stops run 1 before starting run 2 (B2).
    version = 2
    fake.events.push(
      Event.create({
        sequence: 2n,
        payload: JSON.stringify({
          type: 'full-reload',
          path: '/plugin/plain/backend.ts',
        }),
      }),
    )
    await new Promise((r) => setTimeout(r, 30))
    expect(fake.reports.at(-1)?.rung).toBe(ReloadRung.B2)
    expect(timeline).toEqual(['start:1', 'b1:1', 'abort:1', 'start:2'])

    abort.abort()
    fake.events.end()
  })
})
