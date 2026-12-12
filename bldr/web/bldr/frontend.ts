import '../../sdk/dispose-symbol.js'

import {
  ReloadEvent,
  ReloadRung,
  Session,
  SendRequest,
  WatchRequest,
} from '../../frontend/frontend.pb.js'
import type { Frontend } from '../../frontend/frontend_srpc.pb.js'
import {
  classifyVitePayload,
  emitReloadEvent,
  flushPendingReloadEvent,
  persistPendingReloadEvent,
  viewWrapperRouteSegment,
} from './reload-event.js'
import { retryWithAbort } from './retry.js'
import {
  hasRegisteredFacade,
  listRegisteredFacades,
  rebindFacade,
} from './facade-registry.js'
import {
  consumeLastChangedShim,
  listPublishedShims,
  listPublishedViews,
} from './view-registry.js'

/** FrontendHandlers is Vite's module runner transport callback boundary. */
interface FrontendHandlers {
  onMessage(payload: unknown): void
}

/** ViteClientModule is the subset of @vite/client used for observing applied updates. */
interface ViteClientModule {
  createHotContext?: (ownerPath: string) => {
    on?: (event: string, cb: (payload: unknown) => void) => void
  }
}

declare global {
  var __bldrFrontendEnabled: boolean | undefined
  var __bldrFrontendServiceId: string | undefined
  var __bldrFrontendStartup: string | undefined
  var __bldrFrontends: Map<string, FrontendResource> | undefined
}

/** FrontendResource retains one ordered compiler subscription for its owner. */
export class FrontendResource {
  private readonly abort = new AbortController()
  private readonly ready: Promise<Session>
  private resolveReady!: (session: Session) => void
  private rejectReady!: (reason: unknown) => void
  private session?: Session
  private clientReady?: Promise<unknown>
  private observerAttached = false
  private sequence = 0n
  private handlers?: FrontendHandlers
  private readonly pending: unknown[] = []
  private readonly updateSequences = new WeakMap<object, bigint>()
  private pendingResyncCause?: string
  private resyncCounter = 0

  constructor(
    private readonly client: Pick<Frontend, 'Watch' | 'Send'>,
    private readonly onInvalidated: (error: Error) => void = () =>
      location.reload(),
    private readonly reconnect = true,
    private readonly importModule: (url: string) => Promise<unknown> = (url) =>
      import(/* @vite-ignore */ url),
  ) {
    // Print the reason for any previous document reload once the new document boots.
    flushPendingReloadEvent()

    // A compiler snapshot admits this connection before its modules can load.
    this.ready = new Promise((resolve, reject) => {
      this.resolveReady = resolve
      this.rejectReady = reject
    })
    void this.ready.catch(() => {})

    // Reconnection is safe only while the compiler and sequence are unchanged.
    void retryWithAbort(
      this.abort.signal,
      async (signal) => {
        let snapshot = true
        for await (const event of this.client.Watch(
          WatchRequest.create(),
          signal,
        )) {
          signal.throwIfAborted()
          const sequence = event.sequence ?? 0n
          if (snapshot) {
            snapshot = false
            const session = event.session
            if (
              !session?.id ||
              !/^\/b\/fe\/(?:rpc\/[a-zA-Z0-9_-]+\/)?[a-zA-Z0-9-]+\/$/.test(
                session.routePrefix ?? '',
              ) ||
              !session.routePrefix?.endsWith(`/${session.id}/`)
            ) {
              throw new Error('Bldr frontend returned an invalid session')
            }
            if (this.session && this.session.id !== session.id) {
              // Replace the compiler session in place by rebinding shared-package
              // facades and remounting bound views from the new route prefix.
              // Keep pendingResyncCause set until resync succeeds so a failed
              // attempt retries on reconnect instead of silently converging.
              this.pendingResyncCause = 'new session'
              const frontends = (globalThis.__bldrFrontends ??= new Map())
              if (this.session.id && frontends.get(this.session.id) === this) {
                frontends.delete(this.session.id)
              }
              this.session = session
              this.sequence = sequence
              this.handlers = undefined
              this.pending.length = 0
              this.observerAttached = false
              const hadClient = Boolean(this.clientReady)
              this.clientReady = undefined
              frontends.set(session.id, this)
              if (hadClient) {
                const clientURL = session.routePrefix + '@vite/client'
                this.clientReady = this.importModule(clientURL)
                const clientMod = (await this.clientReady) as
                  | ViteClientModule
                  | undefined
                this.attachClientObserver(clientMod)
              }
              await this.resync('new session', session.routePrefix!)
              this.pendingResyncCause = undefined
              continue
            }
            if (
              this.session &&
              this.session.id === session.id &&
              (this.sequence !== sequence || this.pendingResyncCause)
            ) {
              const cause = this.pendingResyncCause ?? 'lost updates'
              this.pendingResyncCause = cause
              this.session = session
              this.sequence = sequence
              await this.resync(cause, session.routePrefix!)
              this.pendingResyncCause = undefined
              continue
            }
            const frontends = (globalThis.__bldrFrontends ??= new Map())
            const existing = frontends.get(session.id)
            if (existing && existing !== this) {
              this.invalidate('Bldr frontend session is already attached')
              return
            }
            this.session = session
            this.sequence = sequence
            frontends.set(session.id, this)
            this.resolveReady(session)
            continue
          }
          if (sequence !== this.sequence + 1n) {
            this.pendingResyncCause = 'lost updates'
            throw new Error('Bldr frontend update history has a gap')
          }
          this.sequence = sequence
          if (event.entrypoints && event.entrypoints.length > 0 && this.session) {
            this.session = Session.create({
              ...this.session,
              entrypoints: [...event.entrypoints],
            })
            this.recordAndReport(
              ReloadEvent.create({
                rung: ReloadRung.ENTRYPOINT_UPDATE,
                replaced: [...event.entrypoints],
                sequence,
                sessionId: this.session.id,
              }),
            )
          }
          if (event.payload) {
            const overflow = this.receive(JSON.parse(event.payload), sequence)
            if (overflow) {
              this.pendingResyncCause = 'lost updates'
              throw new Error('Bldr frontend update consumer fell behind')
            }
          }
        }
        throw new Error('Bldr frontend update stream ended')
      },
      {
        errorCb: (error) => {
          if (!this.reconnect) {
            this.invalidate(
              error instanceof Error ? error.message : String(error),
            )
            return
          }
          console.debug('Bldr frontend reconnecting', error)
        },
      },
    ).catch((error) => {
      if (!this.abort.signal.aborted) this.rejectReady(error)
    })
  }

  /** resolve starts the compiler client before loading an admitted entrypoint. */
  public async resolve(entrypoint: string): Promise<string> {
    // Validate the source against the current compiler attachment.
    const session = await this.getSession()
    if (!session.entrypoints?.includes(entrypoint)) {
      throw new Error(
        `Bldr frontend entrypoint is not configured: ${entrypoint}`,
      )
    }

    // Vite can replace dependencies while the first application graph loads.
    // Start its client independently so a failed import cannot strand a reload.
    const clientURL = session.routePrefix + '@vite/client'
    this.clientReady ??= this.importModule(clientURL)
    const clientMod = (await this.clientReady) as ViteClientModule | undefined
    this.attachClientObserver(clientMod)
    this.abort.signal.throwIfAborted()
    return session.routePrefix + viewWrapperRouteSegment + entrypoint
  }

  /** getSession waits for admission and rejects access after owner release. */
  public async getSession(): Promise<Session> {
    const session = await this.ready
    this.abort.signal.throwIfAborted()
    return this.session ?? session
  }

  /** connect attaches the upstream client after the initial session snapshot. */
  public async connect(handlers: FrontendHandlers): Promise<void> {
    await this.getSession()
    this.handlers = handlers
    handlers.onMessage({ type: 'connected' })
    for (const payload of this.pending.splice(0)) {
      this.deliverToHandlers(payload, this.updateSequences.get(payload as object))
    }
  }

  /** send forwards upstream custom events through the existing RPC client. */
  public async send(payload: unknown): Promise<void> {
    const session = await this.getSession()
    await this.client.Send(
      SendRequest.create({
        sessionId: session.id,
        payload: JSON.stringify(payload),
      }),
      this.abort.signal,
    )
  }

  /** disconnect detaches Vite. Its owner still retains the subscription. */
  public disconnect(): void {
    this.handlers = undefined
  }

  /** release cancels the stream and any delayed reconnect. */
  public release(): void {
    // Cancel this attachment and remove its document-wide transport binding.
    const error = new Error('Bldr frontend attachment closed')
    this.abort.abort(error)
    this.rejectReady(error)
    this.handlers = undefined
    this.pending.length = 0
    if (
      this.session?.id &&
      globalThis.__bldrFrontends?.get(this.session.id) === this
    ) {
      globalThis.__bldrFrontends.delete(this.session.id)
    }
  }

  /** [Symbol.dispose] releases the compiler subscription with its owner. */
  public [Symbol.dispose](): void {
    this.release()
  }

  /** attachClientObserver subscribes once to Vite's post-update lifecycle hook. */
  private attachClientObserver(clientMod: ViteClientModule | undefined): void {
    // Attach once when the loaded @vite/client exposes createHotContext.
    if (this.observerAttached || !clientMod?.createHotContext) return
    const hot = clientMod.createHotContext('/@bldr-frontend-observer')
    if (!hot?.on) return
    this.observerAttached = true

    // Report each applied update with its stream sequence after Vite finishes.
    hot.on('vite:afterUpdate', (payload) => {
      const sequence =
        payload && typeof payload === 'object'
          ? this.updateSequences.get(payload)
          : undefined
      const event = classifyVitePayload(payload, this.session?.id, sequence)
      if (event) this.recordAndReport(event)
    })
  }

  /** receive classifies incoming Vite payloads and forwards them to Vite's client. */
  private receive(payload: unknown, sequence: bigint): boolean {
    // Remember the stream sequence so post-update hooks report the exact update.
    if (payload && typeof payload === 'object') {
      this.updateSequences.set(payload, sequence)
    }

    // A retained authoring view replaces its own compiler after invalidation.
    // Vite must not reload every other open app in the containing document.
    if (
      payload !== null &&
      typeof payload === 'object' &&
      'type' in payload &&
      payload.type === 'full-reload'
    ) {
      if (!this.reconnect) {
        this.invalidate('Frontend configuration changed. Restart the preview.')
        return false
      }
      const event = classifyVitePayload(payload, this.session?.id, sequence)
      if (event) {
        persistPendingReloadEvent(event)
        this.recordAndReport(event)
      }
    } else if (
      payload !== null &&
      typeof payload === 'object' &&
      'type' in payload &&
      payload.type === 'error'
    ) {
      const event = classifyVitePayload(payload, this.session?.id, sequence)
      if (event) this.recordAndReport(event)
    }

    // Deliver immediately to Vite's client or buffer until it connects.
    if (this.handlers) {
      this.deliverToHandlers(payload, sequence)
      return false
    }
    if (this.pending.length < 64) {
      this.pending.push(payload)
      return false
    }
    this.pending.length = 0
    return true
  }

  /**
   * resync rebinds every registered shared-package facade from routePrefix and
   * re-imports every published view wrapper at a fresh timestamp so edited
   * views remount while untouched siblings keep state. Only a missing export
   * on a facade or a changed un-facaded shim reloads the document (F4).
   */
  private async resync(cause: string, routePrefix: string): Promise<void> {
    // Rebind every registered shared-package facade against the current session.
    const started = Date.now()
    const ts = ++this.resyncCounter
    const facades = listRegisteredFacades()
    for (const facade of facades) {
      const nextMod = (await this.importModule(
        `${routePrefix}${facade.servedPath}?t=${ts}`,
      )) as Record<string, unknown> | undefined
      if (nextMod) {
        const res = rebindFacade(facade.servedPath, nextMod)
        if (!res.ok) {
          this.invalidate(
            `removed export ${res.missingExport} in ${facade.servedPath}`,
          )
          return
        }
      }
    }

    // Re-import every published view wrapper and any legacy un-facaded shim.
    const views = listPublishedViews()
    const legacyShims = listPublishedShims().filter(
      (shim) => !hasRegisteredFacade(shim),
    )
    consumeLastChangedShim()
    const urls = [
      ...views.map(
        (entry) => `${routePrefix}${viewWrapperRouteSegment}${entry}?t=${ts}`,
      ),
      ...legacyShims.map((shim) => `${routePrefix}${shim}?t=${ts}`),
    ]
    await Promise.all(urls.map((url) => this.importModule(url)))

    // Reload the document only if an un-facaded legacy shim changed.
    const changedShim = consumeLastChangedShim()
    if (changedShim && !hasRegisteredFacade(changedShim)) {
      this.invalidate(`shared package shim changed: ${changedShim}`)
      return
    }

    // Report the in-document graph resync at rung F3.
    this.recordAndReport(
      ReloadEvent.create({
        rung: ReloadRung.F3,
        cause,
        replaced: [
          ...views,
          ...facades.map((f) => f.servedPath),
          ...legacyShims,
        ],
        durationMs: BigInt(Math.max(0, Date.now() - started)),
        sequence: this.sequence,
        sessionId: this.session?.id,
      }),
    )
  }

  /** deliverToHandlers forwards one payload and emits immediately when no observer is active. */
  private deliverToHandlers(payload: unknown, sequence?: bigint): void {
    this.handlers?.onMessage(payload)
    if (
      !this.observerAttached &&
      payload !== null &&
      typeof payload === 'object' &&
      'type' in payload &&
      payload.type === 'update'
    ) {
      const event = classifyVitePayload(payload, this.session?.id, sequence)
      if (event) this.recordAndReport(event)
    }
  }

  /** recordAndReport logs the reload event locally and forwards it to the devtool. */
  private recordAndReport(event: ReloadEvent): void {
    emitReloadEvent(event)
    void this.client
      .Send(
        SendRequest.create({
          sessionId: event.sessionId ?? this.session?.id,
          reloadEvent: event,
        }),
      )
      .catch(() => {})
  }

  private invalidate(message: string): void {
    // Ignore duplicate invalidations once the attachment is already closed.
    if (this.abort.signal.aborted) return

    // Persist and report the document reload reason before releasing and reloading.
    const event = ReloadEvent.create({
      rung: ReloadRung.F4,
      cause: message,
      replaced: ['document'],
      sequence: this.sequence,
      sessionId: this.session?.id,
    })
    persistPendingReloadEvent(event)
    this.recordAndReport(event)
    this.release()
    this.onInvalidated(new Error(message))
  }
}
