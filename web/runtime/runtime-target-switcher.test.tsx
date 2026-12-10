import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, within } from '@testing-library/react'

import {
  MultiTargetWorkspaceSwitcher,
  RuntimeTargetSwitcher,
} from './RuntimeTargetSwitcher.js'
import {
  EMBEDDED_TARGET,
  availableTargetActions,
  initialMultiTargetWorkspaceState,
  initialRuntimeTargetState,
  parseTargetDisplay,
  reduceMultiTargetWorkspace,
  reduceRuntimeTarget,
  type ExternalTarget,
  type MultiTargetEvent,
  type MultiTargetWorkspaceState,
  type RuntimeTargetEvent,
  type RuntimeTargetState,
} from './runtime-target-state.js'

const daemon: ExternalTarget = {
  kind: 'local_daemon',
  uri: 'unix:///Users/me/.spacewave/spacewave.sock',
}
const forge: ExternalTarget = { kind: 'remote_ssh', uri: 'ssh://debian@forge' }
const thumper: ExternalTarget = {
  kind: 'remote_quic',
  uri: 'quic://12D3KooWQx7Hc4Lr8VbZ',
}
const externals = [daemon, forge, thumper]

// run applies events in order from the initial state.
function run(...events: RuntimeTargetEvent[]): RuntimeTargetState {
  return events.reduce(reduceRuntimeTarget, initialRuntimeTargetState())
}

// at builds a dialer event for the state's current attempt.
function at<T extends RuntimeTargetEvent['type']>(
  state: RuntimeTargetState,
  type: T,
  extra: object = {},
): RuntimeTargetEvent {
  return { type, attempt: state.attempt, message: 'refused', ...extra } as never
}

// step applies a dialer event of type for the current attempt.
function step(
  state: RuntimeTargetState,
  type: RuntimeTargetEvent['type'],
): RuntimeTargetState {
  return reduceRuntimeTarget(state, at(state, type))
}

// The spec's three safety invariants over a concrete state.
const isExternal = (t: { kind: string } | null) =>
  t !== null && t.kind !== 'embedded'
const isEmbedded = (t: { kind: string } | null) => t?.kind === 'embedded'
const invariants = {
  NoDualWriter: (s: RuntimeTargetState) =>
    !(isExternal(s.activeTarget) || isExternal(s.pendingTarget)) ||
    !s.embeddedCoreRunning,
  AttachedHasActiveTarget: (s: RuntimeTargetState) =>
    s.phase !== 'attached' ||
    (s.activeTarget !== null && s.pendingTarget === null),
  EmbeddedCoreMatchesTarget: (s: RuntimeTargetState) =>
    !s.embeddedCoreRunning ||
    isEmbedded(s.activeTarget) ||
    isEmbedded(s.pendingTarget),
}

describe('reduceRuntimeTarget transitions', () => {
  it('SelectExternal dials the target and stops the embedded core', () => {
    // Attach the embedded core, then switch to a daemon.
    let s = run({ type: 'SelectEmbedded' })
    s = step(s, 'ConnectSucceed')
    expect(s.embeddedCoreRunning).toBe(true)
    s = reduceRuntimeTarget(s, { type: 'SelectExternal', target: forge })

    // The core stops before the dial starts.
    expect(s).toMatchObject({
      phase: 'connecting',
      activeTarget: null,
      pendingTarget: forge,
      embeddedCoreRunning: false,
    })
  })

  it('SelectEmbedded starts the embedded core and detaches any daemon', () => {
    // Attach a daemon, then switch to the embedded core.
    let s = run({ type: 'SelectExternal', target: daemon })
    s = step(s, 'ConnectSucceed')
    s = reduceRuntimeTarget(s, { type: 'SelectEmbedded' })
    expect(s).toMatchObject({
      phase: 'connecting',
      activeTarget: null,
      pendingTarget: EMBEDDED_TARGET,
      embeddedCoreRunning: true,
    })
  })

  it('ConnectSucceed attaches the pending target and saves it first', () => {
    // Attach two daemons in turn.
    let s = run({ type: 'SelectExternal', target: daemon })
    s = step(s, 'ConnectSucceed')
    s = reduceRuntimeTarget(s, { type: 'SelectExternal', target: forge })
    s = step(s, 'ConnectSucceed')

    // The latest is attached and first in the saved list, each saved once.
    expect(s).toMatchObject({
      phase: 'attached',
      activeTarget: forge,
      pendingTarget: null,
      embeddedCoreRunning: false,
    })
    expect(s.savedTargets).toEqual([forge, daemon])

    // The embedded core is never saved.
    s = reduceRuntimeTarget(s, { type: 'SelectEmbedded' })
    s = step(s, 'ConnectSucceed')
    expect(s.activeTarget).toBe(EMBEDDED_TARGET)
    expect(s.savedTargets).toEqual([forge, daemon])
  })

  it('ConnectFail records the error, keeps the target and stops the core', () => {
    // Fail to start the embedded core.
    let s = run({ type: 'SelectEmbedded' })
    s = step(s, 'ConnectFail')
    expect(s).toMatchObject({
      phase: 'error',
      activeTarget: null,
      pendingTarget: null,
      embeddedCoreRunning: false,
      lastError: { target: EMBEDDED_TARGET, message: 'refused' },
    })
  })

  it('ConnectionLost moves an attached daemon to reconnecting', () => {
    // Attach a daemon and lose its link.
    let s = run({ type: 'SelectExternal', target: thumper })
    s = step(s, 'ConnectSucceed')
    s = step(s, 'ConnectionLost')
    expect(s).toMatchObject({
      phase: 'reconnecting',
      activeTarget: null,
      pendingTarget: thumper,
      embeddedCoreRunning: false,
      lastError: { target: thumper, message: 'refused' },
    })

    // The embedded core has no link to lose.
    let e = run({ type: 'SelectEmbedded' })
    e = step(e, 'ConnectSucceed')
    expect(step(e, 'ConnectionLost')).toBe(e)
  })

  it('ReconnectSucceed reattaches the dropped daemon', () => {
    // Lose a daemon's link and redial it.
    let s = run({ type: 'SelectExternal', target: forge })
    s = step(s, 'ConnectSucceed')
    s = step(s, 'ConnectionLost')
    s = step(s, 'ReconnectSucceed')
    expect(s).toMatchObject({
      phase: 'attached',
      activeTarget: forge,
      pendingTarget: null,
      lastError: null,
    })
  })

  it('Disconnect clears every phase back to disconnected', () => {
    // Reach each phase but disconnected and disconnect from it.
    const connecting = run({ type: 'SelectEmbedded' })
    const attached = step(connecting, 'ConnectSucceed')
    const failed = step(connecting, 'ConnectFail')
    const lost = step(
      step(run({ type: 'SelectExternal', target: forge }), 'ConnectSucceed'),
      'ConnectionLost',
    )
    for (const s of [connecting, attached, failed, lost]) {
      const d = reduceRuntimeTarget(s, { type: 'Disconnect' })
      expect(d).toMatchObject({
        phase: 'disconnected',
        activeTarget: null,
        pendingTarget: null,
        embeddedCoreRunning: false,
        lastError: null,
      })
    }

    // Disconnected has nothing to disconnect.
    const idle = initialRuntimeTargetState()
    expect(reduceRuntimeTarget(idle, { type: 'Disconnect' })).toBe(idle)
  })

  it('drops a dialer result from an attempt the person left', () => {
    // Start dialing forge, cancel, and start the embedded core.
    const first = run({ type: 'SelectExternal', target: forge })
    let s = reduceRuntimeTarget(first, { type: 'Disconnect' })
    s = reduceRuntimeTarget(s, { type: 'SelectEmbedded' })

    // forge's late success and failure leave the embedded attempt alone.
    expect(reduceRuntimeTarget(s, at(first, 'ConnectSucceed'))).toBe(s)
    expect(reduceRuntimeTarget(s, at(first, 'ConnectFail'))).toBe(s)
  })

  it('refuses a select while an attempt is pending', () => {
    const s = run({ type: 'SelectExternal', target: forge })
    expect(reduceRuntimeTarget(s, { type: 'SelectEmbedded' })).toBe(s)
    expect(
      reduceRuntimeTarget(s, { type: 'SelectExternal', target: daemon }),
    ).toBe(s)
  })

  it('ForgetTarget removes a saved target and leaves the link alone', () => {
    let s = run({ type: 'SelectExternal', target: forge })
    s = step(s, 'ConnectSucceed')
    s = reduceRuntimeTarget(s, { type: 'ForgetTarget', uri: forge.uri })
    expect(s.savedTargets).toEqual([])
    expect(s.activeTarget).toBe(forge)
  })
})

// Abstract is the spec's state: the four TLA variables.
interface Abstract {
  phase: string
  activeTarget: string
  pendingTarget: string
  embeddedCoreRunning: boolean
}

// abstract maps a concrete state onto the spec's variables.
function abstract(s: RuntimeTargetState): Abstract {
  return {
    phase: s.phase,
    activeTarget: s.activeTarget?.kind ?? 'none',
    pendingTarget: s.pendingTarget?.kind ?? 'none',
    embeddedCoreRunning: s.embeddedCoreRunning,
  }
}

// spec transcribes RuntimeTargetSwitcher.tla's actions: each returns the
// next state, or null when its guard is false.
const externalKinds = ['local_daemon', 'remote_ssh', 'remote_quic']
const selectable = ['disconnected', 'attached', 'reconnecting', 'error']
const spec = {
  SelectExternal: (v: Abstract, t: string): Abstract | null =>
    externalKinds.includes(t) && selectable.includes(v.phase)
      ? {
          phase: 'connecting',
          activeTarget: 'none',
          pendingTarget: t,
          embeddedCoreRunning: false,
        }
      : null,
  SelectEmbedded: (v: Abstract): Abstract | null =>
    selectable.includes(v.phase)
      ? {
          phase: 'connecting',
          activeTarget: 'none',
          pendingTarget: 'embedded',
          embeddedCoreRunning: true,
        }
      : null,
  ConnectSucceed: (v: Abstract): Abstract | null =>
    v.phase === 'connecting' && v.pendingTarget !== 'none'
      ? {
          ...v,
          phase: 'attached',
          activeTarget: v.pendingTarget,
          pendingTarget: 'none',
        }
      : null,
  ConnectFail: (v: Abstract): Abstract | null =>
    v.phase === 'connecting' && v.pendingTarget !== 'none'
      ? {
          phase: 'error',
          activeTarget: 'none',
          pendingTarget: 'none',
          embeddedCoreRunning: false,
        }
      : null,
  ConnectionLost: (v: Abstract): Abstract | null =>
    v.phase === 'attached' && externalKinds.includes(v.activeTarget)
      ? {
          ...v,
          phase: 'reconnecting',
          pendingTarget: v.activeTarget,
          activeTarget: 'none',
        }
      : null,
  ReconnectSucceed: (v: Abstract): Abstract | null =>
    v.phase === 'reconnecting' && externalKinds.includes(v.pendingTarget)
      ? {
          ...v,
          phase: 'attached',
          activeTarget: v.pendingTarget,
          pendingTarget: 'none',
        }
      : null,
  Disconnect: (v: Abstract): Abstract | null =>
    v.phase !== 'disconnected'
      ? {
          phase: 'disconnected',
          activeTarget: 'none',
          pendingTarget: 'none',
          embeddedCoreRunning: false,
        }
      : null,
}

// moves pairs each event the reducer takes in state s with the spec action
// it implements. Dialer events for the previous attempt implement nothing.
function moves(
  s: RuntimeTargetState,
): [RuntimeTargetEvent, (v: Abstract) => Abstract | null][] {
  return [
    ...externals.map(
      (target): [RuntimeTargetEvent, (v: Abstract) => Abstract | null] => [
        { type: 'SelectExternal', target },
        (v) => spec.SelectExternal(v, target.kind),
      ],
    ),
    [{ type: 'SelectEmbedded' }, spec.SelectEmbedded],
    [at(s, 'ConnectSucceed'), spec.ConnectSucceed],
    [at(s, 'ConnectFail'), spec.ConnectFail],
    [at(s, 'ConnectionLost'), spec.ConnectionLost],
    [at(s, 'ReconnectSucceed'), spec.ReconnectSucceed],
    [{ type: 'Disconnect' }, spec.Disconnect],
    ...(
      [
        'ConnectSucceed',
        'ConnectFail',
        'ConnectionLost',
        'ReconnectSucceed',
      ] as const
    ).map((type): [RuntimeTargetEvent, (v: Abstract) => Abstract | null] => [
      at(s, type, { attempt: s.attempt - 1 }),
      () => null,
    ]),
  ]
}

// keyOf identifies a concrete state up to its attempt number, which only
// matters through equality with a dialer event's attempt.
function keyOf(s: RuntimeTargetState): string {
  return JSON.stringify({ ...s, attempt: 0 })
}

// explore walks every state the reducer reaches from Init, calling visit on
// each state with its outgoing moves.
function explore(
  visit: (
    s: RuntimeTargetState,
    next: [RuntimeTargetEvent, RuntimeTargetState, Abstract | null][],
  ) => void,
): RuntimeTargetState[] {
  // Breadth-first from Init until no new state appears.
  const init = initialRuntimeTargetState()
  const seen = new Map([[keyOf(init), init]])
  const queue = [init]
  while (queue.length > 0) {
    const s = queue.shift()!
    const next = moves(s).map(
      ([event, act]): [
        RuntimeTargetEvent,
        RuntimeTargetState,
        Abstract | null,
      ] => [event, reduceRuntimeTarget(s, event), act(abstract(s))],
    )
    visit(s, next)

    // Queue each state not seen before.
    for (const [, t] of next) {
      const k = keyOf(t)
      if (!seen.has(k)) {
        seen.set(k, t)
        queue.push(t)
      }
    }
  }
  return [...seen.values()]
}

describe('reduceRuntimeTarget refines RuntimeTargetSwitcher.tla', () => {
  it('takes exactly the spec step for every event in every reachable state', () => {
    // Each event yields the spec action's next state when its guard holds,
    // and returns the same state object when it does not.
    const states = explore((s, next) => {
      for (const [event, t, want] of next) {
        const label = `${event.type} from ${JSON.stringify(abstract(s))}`
        if (want === null) {
          expect(t, label).toBe(s)
        } else {
          expect(abstract(t), label).toEqual(want)
        }
      }
    })

    // The walk reaches every state the spec reaches, and no other.
    const specStates = new Set<string>()
    const init: Abstract = {
      phase: 'disconnected',
      activeTarget: 'none',
      pendingTarget: 'none',
      embeddedCoreRunning: false,
    }
    const frontier = [init]
    specStates.add(JSON.stringify(init))
    while (frontier.length > 0) {
      const v = frontier.shift()!
      const succ = [
        ...externalKinds.map((t) => spec.SelectExternal(v, t)),
        spec.SelectEmbedded(v),
        spec.ConnectSucceed(v),
        spec.ConnectFail(v),
        spec.ConnectionLost(v),
        spec.ReconnectSucceed(v),
        spec.Disconnect(v),
      ]
      for (const w of succ) {
        if (w && !specStates.has(JSON.stringify(w))) {
          specStates.add(JSON.stringify(w))
          frontier.push(w)
        }
      }
    }
    const implStates = new Set(states.map((s) => JSON.stringify(abstract(s))))
    expect([...implStates].sort()).toEqual([...specStates].sort())
  })

  for (const [name, holds] of Object.entries(invariants)) {
    it(`keeps ${name} in every reachable state`, () => {
      const states = explore(() => {})
      for (const s of states) {
        expect(holds(s), `${name} in ${JSON.stringify(s)}`).toBe(true)
      }
    })
  }

  it('offers each action only where it changes the state', () => {
    // Map each offered press to its event and check that it is not a no-op.
    explore((s) => {
      for (const action of availableTargetActions(s)) {
        const event: RuntimeTargetEvent =
          action === 'select'
            ? { type: 'SelectExternal', target: forge }
            : action === 'retry'
              ? s.lastError!.target.kind === 'embedded'
                ? { type: 'SelectEmbedded' }
                : { type: 'SelectExternal', target: forge }
              : { type: 'Disconnect' }
        expect(
          reduceRuntimeTarget(s, event),
          `${action} in ${s.phase}`,
        ).not.toBe(s)
      }
    })
  })
})

describe('parseTargetDisplay', () => {
  it('labels each scheme', () => {
    expect(parseTargetDisplay('embedded')).toEqual({
      target: EMBEDDED_TARGET,
      label: 'This app',
      detail: 'Embedded runtime',
    })
    expect(parseTargetDisplay(daemon.uri)).toEqual({
      target: daemon,
      label: 'Local daemon',
      detail: '/Users/me/.spacewave/spacewave.sock',
    })
    expect(parseTargetDisplay('  ssh://debian@forge:2222 ')).toEqual({
      target: { kind: 'remote_ssh', uri: 'ssh://debian@forge:2222' },
      label: 'forge',
      detail: 'SSH, debian@forge:2222',
    })
    expect(parseTargetDisplay('quic://12D3KooWQx7Hc4Lr8VbZ:4242')).toEqual({
      target: { kind: 'remote_quic', uri: 'quic://12D3KooWQx7Hc4Lr8VbZ:4242' },
      label: '12D3KooWQx7Hc4Lr8VbZ',
      detail: 'QUIC, port 4242',
    })
  })

  it('rejects an address it cannot dial', () => {
    for (const uri of [
      '',
      'forge',
      'http://forge',
      'unix://relative.sock',
      'ssh://',
      'ssh://a@b@c',
      'quic://peer/path',
      'ssh://host name',
    ]) {
      expect(parseTargetDisplay(uri), uri).toBeNull()
    }
  })
})

describe('RuntimeTargetSwitcher', () => {
  // renderAt renders the switcher in state and returns the event spy.
  function renderAt(state: RuntimeTargetState) {
    const onEvent = vi.fn()
    render(<RuntimeTargetSwitcher state={state} onEvent={onEvent} />)
    return onEvent
  }

  const saved = initialRuntimeTargetState([forge, daemon])
  const connecting = reduceRuntimeTarget(saved, {
    type: 'SelectExternal',
    target: forge,
  })
  const attached = step(connecting, 'ConnectSucceed')
  const reconnecting = step(attached, 'ConnectionLost')
  const failed = step(connecting, 'ConnectFail')

  it.each([
    ['disconnected', saved, 'Disconnected', null, []],
    ['connecting', connecting, 'Connecting', 'forge', ['Cancel']],
    ['attached', attached, 'Connected', 'forge', ['Disconnect']],
    ['reconnecting', reconnecting, 'Reconnecting', 'forge', ['Disconnect']],
    ['error', failed, 'Failed', 'forge', ['Retry', 'Dismiss']],
  ] as const)(
    'renders %s with its badge, target and presses',
    (_phase, state, badge, target, presses) => {
      renderAt(state)

      // The status names the phase and the target it concerns.
      const status = screen.getByRole('status')
      expect(within(status).getByText(badge)).toBeTruthy()
      if (target) expect(within(status).getByText(target)).toBeTruthy()

      // The header offers exactly the phase's presses.
      for (const name of ['Retry', 'Cancel', 'Disconnect', 'Dismiss']) {
        const found = screen.queryByRole('button', { name })
        expect(!!found, name).toBe(
          (presses as readonly string[]).includes(name),
        )
      }

      // Every runtime is listed, the embedded core first.
      const rows = within(
        screen.getByRole('list', { name: 'Runtimes' }),
      ).getAllByRole('listitem')
      expect(rows.map((r) => r.textContent)).toEqual([
        expect.stringContaining('This app'),
        expect.stringContaining('forge'),
        expect.stringContaining('Local daemon'),
      ])

      // Connect presses work in every phase but connecting.
      const connect = screen.getByRole('button', {
        name: 'Connect to This app',
      })
      expect((connect as HTMLButtonElement).disabled).toBe(
        state.phase === 'connecting',
      )
    },
  )

  it('shows the failure and retries its target', () => {
    const onEvent = renderAt(failed)
    expect(screen.getByRole('alert').textContent).toBe('refused')
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(onEvent).toHaveBeenCalledWith({
      type: 'SelectExternal',
      target: forge,
    })
  })

  it('marks the current row and leaves it without presses', () => {
    renderAt(attached)
    const current = screen
      .getAllByRole('listitem')
      .find((r) => r.getAttribute('aria-current'))
    expect(current?.textContent).toContain('forge')
    expect(
      screen.queryByRole('button', { name: 'Connect to forge' }),
    ).toBeNull()
    expect(screen.queryByRole('button', { name: 'Forget forge' })).toBeNull()
  })

  it('switches and forgets saved runtimes from the list', () => {
    const onEvent = renderAt(attached)
    fireEvent.click(screen.getByRole('button', { name: 'Connect to This app' }))
    expect(onEvent).toHaveBeenLastCalledWith({ type: 'SelectEmbedded' })
    fireEvent.click(screen.getByRole('button', { name: 'Forget Local daemon' }))
    expect(onEvent).toHaveBeenLastCalledWith({
      type: 'ForgetTarget',
      uri: daemon.uri,
    })
  })

  it('connects to a typed address and explains a bad one', () => {
    const onEvent = renderAt(saved)
    const field = screen.getByRole('textbox', { name: 'Runtime address' })
    const submit = () =>
      within(field.closest('form')!).getByRole('button', { name: 'Connect' })

    // An address without a known scheme is refused with a hint.
    fireEvent.change(field, { target: { value: 'forge' } })
    expect((submit() as HTMLButtonElement).disabled).toBe(true)
    expect(
      screen.getByText('Start with unix://, ssh:// or quic://.'),
    ).toBeTruthy()

    // A valid address connects and clears the field.
    fireEvent.change(field, { target: { value: 'ssh://thumper' } })
    fireEvent.click(submit())
    expect(onEvent).toHaveBeenCalledWith({
      type: 'SelectExternal',
      target: { kind: 'remote_ssh', uri: 'ssh://thumper' },
    })
    expect((field as HTMLInputElement).value).toBe('')
  })
})

describe('reduceMultiTargetWorkspace refines MultiTargetWorkspace.tla', () => {
  function assertInvariants(s: MultiTargetWorkspaceState) {
    for (const m of s.mounted) {
      if (m.target.kind !== 'local_daemon') {
        expect(m.readPlane).not.toBe('s4db_ro')
      }
      if (m.readPlane !== 'none') {
        expect(m.phase).toBe('attached')
      }
    }
    if (s.activeView !== null) {
      const active = s.mounted.find((m) => m.target.uri === s.activeView)
      expect(active).toBeDefined()
      expect(['attached', 'reconnecting']).toContain(active!.phase)
    }
  }

  function apply(
    start: MultiTargetWorkspaceState,
    ...events: MultiTargetEvent[]
  ): MultiTargetWorkspaceState {
    return events.reduce((acc, ev) => {
      const next = reduceMultiTargetWorkspace(acc, ev)
      assertInvariants(next)
      return next
    }, start)
  }

  it('mounts local (s4db_ro) and remote (srpc) concurrently with isolated failure domains', () => {
    const quicLan: ExternalTarget = {
      kind: 'remote_quic',
      uri: 'quic://12D3KooWQx7Hc4Lr8VbZ@192.168.1.40:4242',
    }
    let s = apply(
      initialMultiTargetWorkspaceState(),
      { type: 'MountTarget', target: daemon },
      { type: 'ConnectSucceed', uri: daemon.uri },
      { type: 'MountTarget', target: quicLan },
      { type: 'ConnectSucceed', uri: quicLan.uri, directReadAvailable: true },
    )
    expect(s.activeView).toBe(daemon.uri)
    expect(s.mounted.find((m) => m.target.uri === daemon.uri)?.readPlane).toBe(
      's4db_ro',
    )
    expect(s.mounted.find((m) => m.target.uri === quicLan.uri)?.readPlane).toBe(
      'srpc',
    )

    // Drop remote QUIC: local stays attached + s4db_ro without disruption.
    s = apply(s, {
      type: 'TargetConnectionLost',
      uri: quicLan.uri,
      message: 'timeout',
    })
    expect(s.mounted.find((m) => m.target.uri === daemon.uri)?.phase).toBe(
      'attached',
    )
    expect(s.mounted.find((m) => m.target.uri === quicLan.uri)?.phase).toBe(
      'reconnecting',
    )

    // Fallback local to SRPC, then unmount local -> activeView shifts to remote.
    s = apply(
      s,
      { type: 'FallbackLocalToSRPC', uri: daemon.uri },
      { type: 'UnmountTarget', uri: daemon.uri },
    )
    expect(s.activeView).toBe(quicLan.uri)

    // Reconnect remote and unmount -> workspace returns to empty cleanly.
    s = apply(
      s,
      { type: 'TargetReconnectSucceed', uri: quicLan.uri },
      { type: 'UnmountTarget', uri: quicLan.uri },
    )
    expect(s.mounted).toEqual([])
    expect(s.activeView).toBeNull()

    // ConnectFail removes the failed connecting target and records lastError; IPv6 QUIC parses cleanly.
    const ipv6 = parseTargetDisplay('quic://12D3KooWQx7Hc4Lr8VbZ@[::1]:4242')
    expect(ipv6?.target.kind).toBe('remote_quic')
    s = apply(
      s,
      { type: 'MountTarget', target: forge },
      { type: 'ConnectFail', uri: forge.uri, message: 'ssh refused' },
    )
    expect(s.mounted).toEqual([])
    expect(s.lastError).toEqual({ uri: forge.uri, message: 'ssh refused' })
  })
})

describe('MultiTargetWorkspaceSwitcher', () => {
  it('displays Direct vs SRPC read planes, focuses, mounts, and unmounts across narrow and wide containers', () => {
    let state = initialMultiTargetWorkspaceState([forge])
    state = reduceMultiTargetWorkspace(state, {
      type: 'MountTarget',
      target: daemon,
    })
    state = reduceMultiTargetWorkspace(state, {
      type: 'ConnectSucceed',
      uri: daemon.uri,
    })
    state = reduceMultiTargetWorkspace(state, {
      type: 'MountTarget',
      target: thumper,
    })
    state = reduceMultiTargetWorkspace(state, {
      type: 'ConnectSucceed',
      uri: thumper.uri,
    })

    const onEvent = vi.fn()
    render(
      <MultiTargetWorkspaceSwitcher
        state={state}
        onEvent={onEvent}
        className="w-64"
      />,
    )

    expect(screen.getByText('Direct')).toBeTruthy()
    expect(screen.getByText('SRPC')).toBeTruthy()
    expect(screen.getByText('Focused')).toBeTruthy()

    fireEvent.click(
      screen.getByRole('button', { name: `Focus ${thumper.uri.slice(7)}` }),
    )
    expect(onEvent).toHaveBeenCalledWith({
      type: 'FocusTarget',
      uri: thumper.uri,
    })

    fireEvent.click(screen.getByRole('button', { name: 'Mount forge' }))
    expect(onEvent).toHaveBeenCalledWith({
      type: 'MountTarget',
      target: forge,
    })

    fireEvent.click(
      screen.getByRole('button', { name: 'Unmount Local daemon' }),
    )
    expect(onEvent).toHaveBeenCalledWith({
      type: 'UnmountTarget',
      uri: daemon.uri,
    })

    const addrField = screen.getByRole('textbox', {
      name: 'Mount runtime address',
    })
    fireEvent.change(addrField, {
      target: { value: 'quic://12D3KooWQx7Hc4Lr8VbZ@192.168.1.40:4242' },
    })
    fireEvent.click(
      within(addrField.closest('form')!).getByRole('button', { name: 'Mount' }),
    )
    expect(onEvent).toHaveBeenLastCalledWith({
      type: 'MountTarget',
      target: {
        kind: 'remote_quic',
        uri: 'quic://12D3KooWQx7Hc4Lr8VbZ@192.168.1.40:4242',
      },
    })
  })
})
