import { ReloadEvent, ReloadRung } from '../../frontend/frontend.pb.js'

/** viewWrapperRouteSegment marks generated view wrapper modules in Vite updates. */
export const viewWrapperRouteSegment = '@bldr-view/'

/** reloadEventCustomEvent is dispatched on globalThis when a reload event is applied. */
export const reloadEventCustomEvent = 'bldr:reload-event'

/** lastReloadEventStorageKey persists a document reload reason across location.reload(). */
const lastReloadEventStorageKey = 'bldr:last-reload-event'

/** maxRecordedReloadEvents bounds the in-memory ring buffer of reload events. */
const maxRecordedReloadEvents = 200

/** stylesheetExtensions matches file extensions handled as CSS updates. */
const stylesheetExtensions = /\.(?:css|scss|sass|less|styl|stylus|pcss|postcss)$/i

declare global {
  var __bldrReloadEvents: ReloadEvent[] | undefined
}

/** ViteUpdateEntry describes one module entry in a Vite HMR update payload. */
interface ViteUpdateEntry {
  type?: string
  path?: string
  acceptedPath?: string
  timestamp?: number
  firstInvalidatedBy?: string
}

/** ViteErrorEntry describes the error object in a Vite HMR error payload. */
interface ViteErrorEntry {
  message?: string
  id?: string
  loc?: { file?: string }
}

/** isStylesheetPath reports whether a module URL refers to a stylesheet asset. */
export function isStylesheetPath(path: string): boolean {
  const clean = path.split('?')[0] ?? ''
  return stylesheetExtensions.test(clean)
}

/** isViewWrapperPath reports whether a module URL refers to a generated view wrapper. */
export function isViewWrapperPath(path: string): boolean {
  const clean = path.split('?')[0] ?? ''
  return clean.includes(viewWrapperRouteSegment)
}

/**
 * rungSeverity orders rungs so multi-update payloads report the widest unit
 * replaced.
 */
function rungSeverity(rung: ReloadRung): number {
  switch (rung) {
    case ReloadRung.F0:
      return 1
    case ReloadRung.F1:
      return 2
    case ReloadRung.F2:
      return 3
    case ReloadRung.F3:
      return 4
    case ReloadRung.F4:
      return 5
    default:
      return 0
  }
}

/**
 * classifyVitePayload maps one Vite HMR payload to a typed ReloadEvent.
 * Returns null for protocol chatter such as connected, ping, prune, or custom.
 */
export function classifyVitePayload(
  payload: unknown,
  sessionId?: string,
  sequence?: bigint,
  nowMs: number = Date.now(),
): ReloadEvent | null {
  // Ignore non-object payloads and messages that do not represent a save reaction.
  if (payload === null || typeof payload !== 'object' || !('type' in payload)) {
    return null
  }
  const typed = payload as Record<string, unknown>

  // Classify a module or stylesheet update by its widest replaced unit.
  if (typed.type === 'update') {
    const updates = Array.isArray(typed.updates)
      ? (typed.updates as ViteUpdateEntry[])
      : []
    if (updates.length === 0) {
      return null
    }

    let rung = ReloadRung.F0
    let savedFile = ''
    let cause = ''
    let earliestTimestamp = Number.POSITIVE_INFINITY
    const replaced: string[] = []
    for (const update of updates) {
      const path = update.path ?? ''
      const acceptedPath = update.acceptedPath ?? path
      let candidate = ReloadRung.F1
      if (update.type === 'css-update' || isStylesheetPath(path)) {
        candidate = ReloadRung.F0
      } else if (isViewWrapperPath(acceptedPath) || isViewWrapperPath(path)) {
        candidate = ReloadRung.F2
      }
      if (rungSeverity(candidate) > rungSeverity(rung)) {
        rung = candidate
        savedFile = update.firstInvalidatedBy || path
      } else if (!savedFile) {
        savedFile = update.firstInvalidatedBy || path
      }
      if (candidate === ReloadRung.F2 && !cause) {
        cause = update.firstInvalidatedBy
          ? `unaccepted update in ${update.firstInvalidatedBy}`
          : 'unaccepted update'
      }
      const target = acceptedPath || path
      if (target && !replaced.includes(target)) {
        replaced.push(target)
      }
      if (typeof update.timestamp === 'number' && update.timestamp > 0) {
        earliestTimestamp = Math.min(earliestTimestamp, update.timestamp)
      }
    }

    const durationMs =
      Number.isFinite(earliestTimestamp) && nowMs >= earliestTimestamp
        ? BigInt(Math.round(nowMs - earliestTimestamp))
        : 0n
    return ReloadEvent.create({
      rung,
      cause,
      savedFile,
      replaced,
      durationMs,
      sequence,
      sessionId,
    })
  }

  // Classify a full document reload with Vite's triggering file when present.
  if (typed.type === 'full-reload') {
    const triggeredBy =
      typeof typed.triggeredBy === 'string' ? typed.triggeredBy : ''
    const path = typeof typed.path === 'string' ? typed.path : ''
    const savedFile = triggeredBy || path
    return ReloadEvent.create({
      rung: ReloadRung.F4,
      cause: triggeredBy ? 'unaccepted update' : 'full reload',
      savedFile,
      replaced: ['document'],
      sequence,
      sessionId,
    })
  }

  // Classify a transform or compilation error that replaced nothing.
  if (typed.type === 'error') {
    const err =
      typed.err && typeof typed.err === 'object'
        ? (typed.err as ViteErrorEntry)
        : undefined
    const savedFile = err?.loc?.file || err?.id || ''
    return ReloadEvent.create({
      rung: ReloadRung.ERROR,
      cause: err?.message || 'compilation error',
      savedFile,
      sequence,
      sessionId,
    })
  }

  return null
}

/** formatReloadRung returns the short rung label printed in console and terminal lines. */
export function formatReloadRung(rung: ReloadRung | undefined): string {
  switch (rung) {
    case ReloadRung.F0:
      return 'F0'
    case ReloadRung.F1:
      return 'F1'
    case ReloadRung.F2:
      return 'F2'
    case ReloadRung.F3:
      return 'F3'
    case ReloadRung.F4:
      return 'F4'
    case ReloadRung.B1:
      return 'B1'
    case ReloadRung.B2:
      return 'B2'
    case ReloadRung.P1:
      return 'P1'
    case ReloadRung.P2:
      return 'P2'
    case ReloadRung.ERROR:
      return 'ERROR'
    case ReloadRung.ENTRYPOINT_UPDATE:
      return 'ENTRYPOINT_UPDATE'
    default:
      return 'UNKNOWN'
  }
}

/** formatReloadEventLine renders one compact console line for a ReloadEvent. */
export function formatReloadEventLine(event: ReloadEvent): string {
  // Lead with the rung label and the saved file or replaced targets.
  const parts: string[] = ['[reload]', formatReloadRung(event.rung)]
  if (event.savedFile) {
    parts.push(event.savedFile)
  } else if (event.replaced && event.replaced.length > 0) {
    parts.push(event.replaced.join(', '))
  }

  // Append the cause and elapsed time when available.
  const details: string[] = []
  if (event.cause) {
    details.push(event.cause)
  }
  if (event.durationMs && event.durationMs > 0n) {
    details.push(`${event.durationMs.toString()}ms`)
  }
  if (details.length > 0) {
    parts.push(`(${details.join(', ')})`)
  }
  return parts.join(' ')
}

/**
 * persistPendingReloadEvent saves a document reload event in sessionStorage so
 * the reason prints after the reloaded document starts.
 */
export function persistPendingReloadEvent(event: ReloadEvent): void {
  try {
    globalThis.sessionStorage?.setItem(
      lastReloadEventStorageKey,
      ReloadEvent.toJsonString(event),
    )
  } catch {
    // Storage may be unavailable in tests or restricted contexts.
  }
}

/**
 * flushPendingReloadEvent prints and clears any document reload event saved
 * before the previous document reloaded.
 */
export function flushPendingReloadEvent(): ReloadEvent | null {
  // Read and immediately remove any pending reload record from storage.
  let raw: string | null | undefined
  try {
    raw = globalThis.sessionStorage?.getItem(lastReloadEventStorageKey)
    if (raw) {
      globalThis.sessionStorage?.removeItem(lastReloadEventStorageKey)
    }
  } catch {
    return null
  }
  if (!raw) {
    return null
  }

  // Decode the stored event and print its reason once on the new document.
  try {
    const event = ReloadEvent.fromJsonString(raw)
    console.info(
      `[reload] previous document reload: ${formatReloadEventLine(event)}`,
    )
    return event
  } catch {
    return null
  }
}

/**
 * emitReloadEvent logs one console line, records the event in globalThis, and
 * dispatches a browser event for test harnesses.
 */
export function emitReloadEvent(event: ReloadEvent): void {
  // Print one console line matching the severity of the reload rung.
  const line = formatReloadEventLine(event)
  if (event.rung === ReloadRung.ERROR) {
    console.error(line)
  } else {
    console.info(line)
  }

  // Retain a bounded history for browser inspection and E2E assertions.
  const history = (globalThis.__bldrReloadEvents ??= [])
  history.push(event)
  if (history.length > maxRecordedReloadEvents) {
    history.splice(0, history.length - maxRecordedReloadEvents)
  }

  // Notify any DOM event listeners without letting listener errors escape.
  if (typeof globalThis.dispatchEvent === 'function') {
    try {
      globalThis.dispatchEvent(
        new CustomEvent(reloadEventCustomEvent, { detail: event }),
      )
    } catch {
      // Event dispatch is diagnostic only.
    }
  }
}
