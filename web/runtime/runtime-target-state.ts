// runtime-target-state is the pure state machine for the runtime target
// switcher: which Spacewave runtime the UI shell is attached to, a daemon over
// a Unix socket, SSH or QUIC, or the embedded core in this app. It refines
// RuntimeTargetSwitcher.tla. Each spec action is one event of the same name,
// and the state's types make the spec's safety invariants unrepresentable:
//
//   NoDualWriter: a state that names an external target has
//   embeddedCoreRunning false.
//   EmbeddedCoreMatchesTarget: embeddedCoreRunning is true only beside the
//   embedded target.
//   AttachedHasActiveTarget: attached names its target and nothing pending.
//
// The reducer is total: an event whose spec guard is false returns the same
// state object, so a caller can test for a no-op with ===.

// ExternalTargetKind names a runtime reached over a transport, which owns its
// own state directory and its single s4db writer.
export type ExternalTargetKind = 'local_daemon' | 'remote_ssh' | 'remote_quic'

// RuntimeTargetKind names every runtime the shell can attach to.
export type RuntimeTargetKind = ExternalTargetKind | 'embedded'

// ExternalTarget is a daemon reached at uri, such as unix:///path/to.sock,
// ssh://user@host:22 or quic://peer.
export interface ExternalTarget {
  kind: ExternalTargetKind
  uri: string
}

// EmbeddedTarget is the runtime core running inside this app.
export interface EmbeddedTarget {
  kind: 'embedded'
  uri: typeof EMBEDDED_URI
}

// RuntimeTarget is any runtime the shell can attach to.
export type RuntimeTarget = ExternalTarget | EmbeddedTarget

// EMBEDDED_URI is the URI that names the embedded core.
export const EMBEDDED_URI = 'embedded'

// EMBEDDED_TARGET is the one embedded target.
export const EMBEDDED_TARGET: EmbeddedTarget = {
  kind: 'embedded',
  uri: EMBEDDED_URI,
}

// RuntimeTargetPhase is the switcher's phase, as in the spec's Phases.
export type RuntimeTargetPhase =
  | 'disconnected'
  | 'connecting'
  | 'attached'
  | 'reconnecting'
  | 'error'

// TargetError is why the last attempt on target failed or dropped.
export interface TargetError {
  target: RuntimeTarget
  message: string
}

// Occupied pairs a target with the embedded core flag it implies: the core
// runs exactly when the target is the embedded one.
type Occupied<K extends 'activeTarget' | 'pendingTarget'> =
  | ({ [P in K]: ExternalTarget } & { embeddedCoreRunning: false })
  | ({ [P in K]: EmbeddedTarget } & { embeddedCoreRunning: true })

// RuntimeTargetSession is the connection part of the state, one case per
// phase, each holding only the values that phase can have.
export type RuntimeTargetSession =
  // disconnected: nothing attached, nothing pending.
  | {
      phase: 'disconnected'
      activeTarget: null
      pendingTarget: null
      embeddedCoreRunning: false
      lastError: null
    }
  // connecting: dialing pendingTarget, or starting the embedded core.
  | ({
      phase: 'connecting'
      activeTarget: null
      lastError: null
    } & Occupied<'pendingTarget'>)
  // attached: activeTarget serves the shell.
  | ({
      phase: 'attached'
      pendingTarget: null
      lastError: null
    } & Occupied<'activeTarget'>)
  // reconnecting: the link to an external target dropped and the dialer is
  // redialing it. Only an external link can drop. lastError says why, when
  // the dialer knows.
  | {
      phase: 'reconnecting'
      activeTarget: null
      pendingTarget: ExternalTarget
      embeddedCoreRunning: false
      lastError: TargetError | null
    }
  // error: the last attempt failed. lastError keeps its target for retry.
  | {
      phase: 'error'
      activeTarget: null
      pendingTarget: null
      embeddedCoreRunning: false
      lastError: TargetError
    }

// RuntimeTargetState is the switcher's whole state.
export type RuntimeTargetState = RuntimeTargetSession & {
  // attempt numbers the current connection attempt. Every user select or
  // disconnect starts a new one, and the dialer tags each result with the
  // attempt it belongs to, so a result that arrives after the user moved on
  // is dropped instead of attaching a target nobody asked for.
  attempt: number
  // savedTargets are the external targets this shell has attached to, most
  // recent first, one per URI. The embedded target is always available and is
  // never saved.
  savedTargets: readonly ExternalTarget[]
}

// RuntimeTargetUserEvent is an event the person causes from the switcher.
export type RuntimeTargetUserEvent =
  | { type: 'SelectExternal'; target: ExternalTarget }
  | { type: 'SelectEmbedded' }
  | { type: 'Disconnect' }
  | { type: 'ForgetTarget'; uri: string }

// RuntimeTargetDialerEvent is a result the dialer reports for attempt.
export type RuntimeTargetDialerEvent =
  | { type: 'ConnectSucceed'; attempt: number }
  | { type: 'ConnectFail'; attempt: number; message: string }
  | { type: 'ConnectionLost'; attempt: number; message?: string }
  | { type: 'ReconnectSucceed'; attempt: number }

// RuntimeTargetEvent is any event the reducer takes.
export type RuntimeTargetEvent =
  | RuntimeTargetUserEvent
  | RuntimeTargetDialerEvent

// initialRuntimeTargetState is the spec's Init with the given saved targets.
export function initialRuntimeTargetState(
  savedTargets: readonly ExternalTarget[] = [],
): RuntimeTargetState {
  return { ...disconnected, attempt: 0, savedTargets }
}

// disconnected is the session the spec's Init and Disconnect produce.
const disconnected = {
  phase: 'disconnected',
  activeTarget: null,
  pendingTarget: null,
  embeddedCoreRunning: false,
  lastError: null,
} as const

// isExternalTarget reports whether target is reached over a transport.
export function isExternalTarget(
  target: RuntimeTarget,
): target is ExternalTarget {
  return target.kind !== 'embedded'
}

// selectTargetEvent is the select event for target.
export function selectTargetEvent(
  target: RuntimeTarget,
): RuntimeTargetUserEvent {
  return isExternalTarget(target)
    ? { type: 'SelectExternal', target }
    : { type: 'SelectEmbedded' }
}

// canSelect is the guard the spec's SelectExternal and SelectEmbedded share:
// any phase but connecting.
function canSelect(state: RuntimeTargetState): boolean {
  return state.phase !== 'connecting'
}

// reduceRuntimeTarget applies event to state, following the spec action of
// the same name. A dialer result for another attempt is dropped.
export function reduceRuntimeTarget(
  state: RuntimeTargetState,
  event: RuntimeTargetEvent,
): RuntimeTargetState {
  switch (event.type) {
    // SelectExternal stops any embedded core before dialing, so two writers
    // never share a state directory.
    case 'SelectExternal':
      if (!canSelect(state)) return state
      return {
        phase: 'connecting',
        activeTarget: null,
        pendingTarget: event.target,
        embeddedCoreRunning: false,
        lastError: null,
        attempt: state.attempt + 1,
        savedTargets: state.savedTargets,
      }

    // SelectEmbedded detaches from any daemon and starts the embedded core.
    case 'SelectEmbedded':
      if (!canSelect(state)) return state
      return {
        phase: 'connecting',
        activeTarget: null,
        pendingTarget: EMBEDDED_TARGET,
        embeddedCoreRunning: true,
        lastError: null,
        attempt: state.attempt + 1,
        savedTargets: state.savedTargets,
      }

    // ConnectSucceed attaches the pending target and saves it.
    case 'ConnectSucceed':
      if (state.phase !== 'connecting' || event.attempt !== state.attempt) {
        return state
      }
      return attach(state, state.pendingTarget)

    // ConnectFail drops the attempt, stops any embedded core and keeps the
    // target for retry.
    case 'ConnectFail':
      if (state.phase !== 'connecting' || event.attempt !== state.attempt) {
        return state
      }
      return {
        phase: 'error',
        activeTarget: null,
        pendingTarget: null,
        embeddedCoreRunning: false,
        lastError: { target: state.pendingTarget, message: event.message },
        attempt: state.attempt,
        savedTargets: state.savedTargets,
      }

    // ConnectionLost moves an attached external target back to pending while
    // the dialer redials it. The embedded core has no link to lose.
    case 'ConnectionLost':
      if (
        state.phase !== 'attached' ||
        event.attempt !== state.attempt ||
        !isExternalTarget(state.activeTarget)
      ) {
        return state
      }
      return {
        phase: 'reconnecting',
        activeTarget: null,
        pendingTarget: state.activeTarget,
        embeddedCoreRunning: false,
        lastError: event.message
          ? { target: state.activeTarget, message: event.message }
          : null,
        attempt: state.attempt,
        savedTargets: state.savedTargets,
      }

    // ReconnectSucceed reattaches the target that dropped.
    case 'ReconnectSucceed':
      if (state.phase !== 'reconnecting' || event.attempt !== state.attempt) {
        return state
      }
      return attach(state, state.pendingTarget)

    // Disconnect detaches, cancels a pending attempt, stops any embedded core
    // and clears the error.
    case 'Disconnect':
      if (state.phase === 'disconnected') return state
      return {
        ...disconnected,
        attempt: state.attempt + 1,
        savedTargets: state.savedTargets,
      }

    // ForgetTarget removes a saved target. It leaves the connection alone.
    case 'ForgetTarget': {
      const savedTargets = state.savedTargets.filter((t) => t.uri !== event.uri)
      if (savedTargets.length === state.savedTargets.length) return state
      return { ...state, savedTargets }
    }
  }
}

// attach is the attached state for target, which moves to the front of the
// saved targets when it is external.
function attach(
  state: RuntimeTargetState,
  target: RuntimeTarget,
): RuntimeTargetState {
  // Keep the embedded core running only for the embedded target.
  const session: RuntimeTargetSession = isExternalTarget(target)
    ? {
        phase: 'attached',
        activeTarget: target,
        pendingTarget: null,
        embeddedCoreRunning: false,
        lastError: null,
      }
    : {
        phase: 'attached',
        activeTarget: target,
        pendingTarget: null,
        embeddedCoreRunning: true,
        lastError: null,
      }

  // Save the external target, most recent first.
  const savedTargets = isExternalTarget(target)
    ? [target, ...state.savedTargets.filter((t) => t.uri !== target.uri)]
    : state.savedTargets
  return { ...session, attempt: state.attempt, savedTargets }
}

// TargetAction is a press the switcher offers. Retry selects the failed
// target again. Cancel, disconnect and dismiss each send Disconnect, named
// for what it ends in that phase.
export type TargetAction =
  | 'select'
  | 'retry'
  | 'cancel'
  | 'disconnect'
  | 'dismiss'

// availableTargetActions lists the presses that succeed in state, so the
// switcher shows exactly these.
export function availableTargetActions(
  state: RuntimeTargetState,
): readonly TargetAction[] {
  switch (state.phase) {
    case 'disconnected':
      return ['select']
    case 'connecting':
      return ['cancel']
    case 'attached':
    case 'reconnecting':
      return ['select', 'disconnect']
    case 'error':
      return ['select', 'retry', 'dismiss']
  }
}

// TargetDisplay is a parsed runtime target with the words that name it.
export interface TargetDisplay {
  target: RuntimeTarget
  // label names the runtime: a host or peer, or a fixed name for the local
  // daemon and the embedded core.
  label: string
  // detail is the transport and address, such as SSH, user@host:2222.
  detail: string
}

// uriPattern splits a target URI into its scheme and the rest.
const uriPattern = /^(unix|ssh|quic):\/\/(.+)$/

// sshPattern splits an SSH address into [user@]host[:port][/path].
const sshPattern =
  /^(?:([^@/\s]+)@)?([^@:/\s]+|\[[^\]\s]+\])(?::(\d{1,5}))?(\/\S*)?$/

// quicPattern splits a QUIC address into [peer@]host[:port], supporting IPv6
// bracketed literals such as [::1]. A peer ID is case-sensitive base58.
const quicPattern = /^(?:([^@:/\s]+)@)?([^@:/\s]+|\[[^\]\s]+\])(?::(\d{1,5}))?$/

// parseTargetDisplay parses a runtime target URI and labels it: unix:// with
// an absolute or home-relative socket path, ssh://[user@]host[:port], or
// quic://[peer@]host[:port], or embedded. It returns null for anything else.
export function parseTargetDisplay(uri: string): TargetDisplay | null {
  // Name the embedded core.
  const trimmed = uri.trim()
  if (trimmed === EMBEDDED_URI) {
    return {
      target: EMBEDDED_TARGET,
      label: 'This app',
      detail: 'Embedded runtime',
    }
  }

  // Split the scheme from the address.
  const match = uriPattern.exec(trimmed)
  if (!match) return null
  const [, scheme, rest] = match

  // Name a local daemon by its socket path.
  if (scheme === 'unix') {
    if (!rest.startsWith('/') && !rest.startsWith('~/')) return null
    return {
      target: { kind: 'local_daemon', uri: trimmed },
      label: 'Local daemon',
      detail: rest,
    }
  }

  // Name an SSH daemon by its host.
  if (scheme === 'ssh') {
    const ssh = sshPattern.exec(rest)
    if (!ssh) return null
    const [, user, host, port] = ssh
    const address = (user ? `${user}@` : '') + host + (port ? `:${port}` : '')
    return {
      target: { kind: 'remote_ssh', uri: trimmed },
      label: host,
      detail: `SSH, ${address}`,
    }
  }

  // Name a QUIC daemon by its host or peer.
  const quic = quicPattern.exec(rest)
  if (!quic) return null
  const [, peer, host, port] = quic
  const addr = port ? `${host}:${port}` : host
  return {
    target: { kind: 'remote_quic', uri: trimmed },
    label: peer ? host : host,
    detail: peer ? `QUIC, ${addr}` : port ? `QUIC, port ${port}` : 'QUIC',
  }
}

// ReadPlane identifies how a mounted runtime target reads blocks and objects.
// Matches ReadPlanes in core/resource/proxy/MultiTargetWorkspace.tla.
export type ReadPlane = 'none' | 'srpc' | 's4db_ro'

// MountedTargetPhase is the connection phase of one concurrently mounted target.
export type MountedTargetPhase = 'connecting' | 'attached' | 'reconnecting'

// MountedTarget holds one concurrently mounted runtime target's isolated state.
export interface MountedTarget {
  target: ExternalTarget
  phase: MountedTargetPhase
  readPlane: ReadPlane
  lastError: string | null
}

// MultiTargetWorkspaceState holds all concurrently mounted targets, the focused
// activeView URI, saved external targets, and the last mount error if any.
// Refines MultiTargetWorkspace.tla.
export interface MultiTargetWorkspaceState {
  mounted: readonly MountedTarget[]
  activeView: string | null
  savedTargets: readonly ExternalTarget[]
  lastError: { uri: string; message: string } | null
}

// MultiTargetUserEvent is a person-initiated action in the multi-target workspace.
export type MultiTargetUserEvent =
  | { type: 'MountTarget'; target: ExternalTarget }
  | { type: 'FocusTarget'; uri: string }
  | { type: 'UnmountTarget'; uri: string }
  | { type: 'ForgetTarget'; uri: string }

// MultiTargetDialerEvent is a transport/storage event reported for one target URI.
export type MultiTargetDialerEvent =
  | { type: 'ConnectSucceed'; uri: string; directReadAvailable?: boolean }
  | { type: 'ConnectFail'; uri: string; message: string }
  | { type: 'TargetConnectionLost'; uri: string; message?: string }
  | {
      type: 'TargetReconnectSucceed'
      uri: string
      directReadAvailable?: boolean
    }
  | { type: 'FallbackLocalToSRPC'; uri: string }

// MultiTargetEvent is any event handled by reduceMultiTargetWorkspace.
export type MultiTargetEvent = MultiTargetUserEvent | MultiTargetDialerEvent

// initialMultiTargetWorkspaceState returns an empty workspace with saved targets.
export function initialMultiTargetWorkspaceState(
  savedTargets: readonly ExternalTarget[] = [],
): MultiTargetWorkspaceState {
  return { mounted: [], activeView: null, savedTargets, lastError: null }
}

// readPlaneLabel returns a concise badge label for an attached target's read plane.
export function readPlaneLabel(plane: ReadPlane): string | null {
  if (plane === 's4db_ro') return 'Direct'
  if (plane === 'srpc') return 'SRPC'
  return null
}

// defaultReadPlaneFor enforces NoRemoteDirectDisk from MultiTargetWorkspace.tla:
// only local_daemon targets may activate direct s4db_ro reads.
function defaultReadPlaneFor(
  target: ExternalTarget,
  directReadAvailable = true,
): ReadPlane {
  if (target.kind === 'local_daemon' && directReadAvailable) {
    return 's4db_ro'
  }
  return 'srpc'
}

// reduceMultiTargetWorkspace applies event to state while preserving every
// invariant of MultiTargetWorkspace.tla (NoRemoteDirectDisk,
// ReadPlaneRequiresAttached, ActiveViewIsMounted).
export function reduceMultiTargetWorkspace(
  state: MultiTargetWorkspaceState,
  event: MultiTargetEvent,
): MultiTargetWorkspaceState {
  switch (event.type) {
    case 'MountTarget': {
      if (state.mounted.some((m) => m.target.uri === event.target.uri)) {
        return state
      }
      const next: MountedTarget = {
        target: event.target,
        phase: 'connecting',
        readPlane: 'none',
        lastError: null,
      }
      return {
        ...state,
        mounted: [...state.mounted, next],
      }
    }

    case 'ConnectSucceed': {
      const idx = state.mounted.findIndex(
        (m) => m.target.uri === event.uri && m.phase === 'connecting',
      )
      if (idx === -1) return state
      const entry = state.mounted[idx]
      const updated: MountedTarget = {
        ...entry,
        phase: 'attached',
        readPlane: defaultReadPlaneFor(entry.target, event.directReadAvailable),
        lastError: null,
      }
      const mounted = state.mounted.map((m, i) => (i === idx ? updated : m))
      const savedTargets = [
        entry.target,
        ...state.savedTargets.filter((t) => t.uri !== entry.target.uri),
      ]
      return {
        mounted,
        activeView: state.activeView ?? entry.target.uri,
        savedTargets,
        lastError: state.lastError?.uri === event.uri ? null : state.lastError,
      }
    }

    case 'ConnectFail': {
      const idx = state.mounted.findIndex(
        (m) => m.target.uri === event.uri && m.phase === 'connecting',
      )
      if (idx === -1) return state
      const mounted = state.mounted.filter((_, i) => i !== idx)
      return {
        ...state,
        mounted,
        lastError: { uri: event.uri, message: event.message },
      }
    }

    case 'FocusTarget': {
      const target = state.mounted.find((m) => m.target.uri === event.uri)
      if (
        !target ||
        (target.phase !== 'attached' && target.phase !== 'reconnecting') ||
        state.activeView === event.uri
      ) {
        return state
      }
      return { ...state, activeView: event.uri }
    }

    case 'TargetConnectionLost': {
      const idx = state.mounted.findIndex(
        (m) => m.target.uri === event.uri && m.phase === 'attached',
      )
      if (idx === -1) return state
      const mounted = state.mounted.map((m, i) =>
        i === idx
          ? {
              ...m,
              phase: 'reconnecting' as const,
              readPlane: 'none' as const,
              lastError: event.message ?? null,
            }
          : m,
      )
      return { ...state, mounted }
    }

    case 'TargetReconnectSucceed': {
      const idx = state.mounted.findIndex(
        (m) => m.target.uri === event.uri && m.phase === 'reconnecting',
      )
      if (idx === -1) return state
      const entry = state.mounted[idx]
      const mounted = state.mounted.map((m, i) =>
        i === idx
          ? {
              ...m,
              phase: 'attached' as const,
              readPlane: defaultReadPlaneFor(
                entry.target,
                event.directReadAvailable,
              ),
              lastError: null,
            }
          : m,
      )
      return { ...state, mounted }
    }

    case 'FallbackLocalToSRPC': {
      const idx = state.mounted.findIndex(
        (m) =>
          m.target.uri === event.uri &&
          m.phase === 'attached' &&
          m.readPlane === 's4db_ro',
      )
      if (idx === -1) return state
      const mounted = state.mounted.map((m, i) =>
        i === idx ? { ...m, readPlane: 'srpc' as const } : m,
      )
      return { ...state, mounted }
    }

    case 'UnmountTarget': {
      const mounted = state.mounted.filter((m) => m.target.uri !== event.uri)
      if (mounted.length === state.mounted.length) return state
      let activeView = state.activeView
      if (activeView === event.uri) {
        const fallback = mounted.find(
          (m) => m.phase === 'attached' || m.phase === 'reconnecting',
        )
        activeView = fallback ? fallback.target.uri : null
      }
      return { ...state, mounted, activeView }
    }

    case 'ForgetTarget': {
      const savedTargets = state.savedTargets.filter((t) => t.uri !== event.uri)
      if (savedTargets.length === state.savedTargets.length) return state
      return { ...state, savedTargets }
    }
  }
}
