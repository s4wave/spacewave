import * as fc from 'fast-check'
import { describe, expect, it } from 'vitest'

import {
  KconfigDomain,
  type KconfigEdit,
} from '@go/github.com/s4wave/spacewave/os/kconfig/kconfig.pb.js'
import type { SolveState } from '@go/github.com/s4wave/spacewave/os/workspace/authoring.pb.js'
import { SkiffOSWorkspace } from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'

import {
  type AuthoringEvent,
  type AuthoringModel,
  authoringReducer,
  canBuild,
  canSave,
  initialAuthoring,
  isBehind,
  layerPlanStale,
  solveStageText,
} from './authoring-model.js'

// The events of OSEditor.tla, drawn against the model they apply to: an
// answer names the active draft revision or an older one, so late answers
// are in reach.
const answer = (m: AuthoringModel, back: number) =>
  m.draftRevision - BigInt(Math.min(back, Number(m.draftRevision)))

const resolved = (rev: bigint, ok: boolean): SolveState => ({
  draftRevision: rev,
  state: {
    case: 'resolved',
    value: {
      canSave: ok,
      linux: { minimalFragment: 'CONFIG_WIREGUARD=m\n', roundtripVerified: ok },
    },
  },
})

const edit = (n: number, reset: boolean): KconfigEdit => ({
  domain: n % 2 ? KconfigDomain.LINUX : KconfigDomain.BUILDROOT,
  symbolName: n % 2 ? 'CONFIG_WIREGUARD' : 'BR2_PACKAGE_JQ',
  value: reset ? '' : n % 2 ? 'm' : 'y',
  reset,
})

type Step = (m: AuthoringModel) => AuthoringEvent

const steps: fc.Arbitrary<Step> = fc.oneof(
  fc.tuple(fc.nat(3), fc.boolean()).map(([n, r]): Step => () => ({
    type: 'editSymbol',
    edit: edit(n, r),
  })),
  fc.constantFrom<Step>(
    (m) => ({
      type: 'editWorkspace',
      workspace: {
        ...m.workspace,
        board: m.workspace.board === 'pi/4' ? 'virt/qemu' : 'pi/4',
      },
    }),
    () => ({ type: 'discard' }),
    () => ({ type: 'keepMine' }),
    () => ({ type: 'resolveRequested' }),
    () => ({ type: 'saveRequested' }),
  ),
  fc
    .tuple(
      fc.nat(2),
      fc.constantFrom('ok', 'unverified', 'conflict', 'failed', 'lost'),
    )
    .map(([back, kind]): Step => (m) => {
      const rev = answer(m, back)
      if (kind === 'failed')
        return { type: 'solveFailed', revision: rev, message: 'boom' }
      if (kind === 'lost')
        return { type: 'workerLost', revision: rev, reason: 'offline' }
      if (kind === 'conflict')
        return {
          type: 'solved',
          state: { draftRevision: rev, state: { case: 'conflict', value: {} } },
        }
      return { type: 'solved', state: resolved(rev, kind === 'ok') }
    }),
  fc
    .tuple(fc.nat(1), fc.constantFrom('saved', 'conflict', 'refused', 'error'))
    .map(([back, kind]): Step => (m) => {
      const rev = answer(m, back)
      if (kind === 'error')
        return { type: 'saveFailed', revision: rev, message: 'down' }
      const next = m.committedRevision + 1n
      return {
        type: 'saveSettled',
        revision: rev,
        response: {
          saved: kind === 'saved',
          state:
            kind === 'saved'
              ? {
                  committedRevision: next,
                  workspace: { ...m.workspace, draftRevision: next },
                }
              : kind === 'conflict'
                ? { solveState: { state: { case: 'conflict', value: {} } } }
                : {},
        },
      }
    }),
  fc.nat(2).map((bump): Step => (m) => ({
    type: 'saved',
    workspace: {
      ...m.committed,
      draftRevision: m.committedRevision + BigInt(bump),
    },
  })),
  fc.nat(2).map((bump): Step => (m) => ({
    type: 'state',
    state: {
      workspace: { ...m.workspace, board: 'server/draft' },
      activeDraftRevision: m.draftRevision + BigInt(bump),
    },
  })),
  fc.tuple(fc.nat(3), fc.boolean()).map(([back, replace]): Step => (m) => ({
    type: 'imported',
    replace,
    state: {
      workspace: { ...m.committed, skiffosSourceKey: 'git/repo/skiffos' },
      activeDraftRevision: m.committedRevision + BigInt(back),
    },
  })),
)

describe('authoringReducer', () => {
  it('keeps the rules of OSEditor.tla over any event sequence', async () => {
    await fc.assert(
      fc.property(fc.array(steps, { maxLength: 40 }), (seq) => {
        let m = initialAuthoring({ name: 'demo', board: 'pi/4' })
        for (const step of seq) {
          const e = step(m)
          const prev = m
          m = authoringReducer(m, e)
          // The draft revision never decreases, and the solve shown is for it.
          expect(m.draftRevision >= prev.draftRevision).toBe(true)
          expect(m.solve.draftRevision).toBe(m.draftRevision)
          // An answer for an older draft changes nothing.
          if (
            (e.type === 'solved' &&
              e.state.draftRevision !== prev.draftRevision) ||
            ((e.type === 'solveFailed' || e.type === 'workerLost') &&
              e.revision !== prev.draftRevision)
          )
            expect(m).toBe(prev)
          // Save works only for a verified answer to the active draft.
          if (canSave(m)) {
            const s = m.solve.state
            expect(s?.case).toBe('resolved')
            expect(m.dirty).toBe(true)
            // Save sends the base the World still holds.
            expect(isBehind(m)).toBe(false)
            expect(m.baseRevision).toBe(m.committedRevision)
          }
          // A remote save never moves a changed draft's fence.
          if (e.type === 'saved' && m.dirty)
            expect(m.baseRevision).toBe(prev.baseRevision)
          // A clean, idle draft is fenced on the saved revision.
          if (!m.dirty && m.save.kind !== 'saving')
            expect(m.baseRevision).toBe(m.committedRevision)
          // Build works only for the saved OS Config.
          if (canBuild(m)) expect(m.dirty).toBe(false)
          // A save in flight takes no edits.
          if (
            prev.save.kind === 'saving' &&
            (e.type === 'editSymbol' || e.type === 'editWorkspace')
          )
            expect(m).toBe(prev)
          // dirty is exactly a draft that differs from the saved OS Config.
          if (m.save.kind !== 'saving')
            expect(m.dirty).toBe(
              m.edits.length > 0 ||
                !SkiffOSWorkspace.equals(m.committed, m.workspace),
            )
          // At most one edit per domain and symbol.
          const keys = m.edits.map((x) => `${x.domain}:${x.symbolName}`)
          expect(new Set(keys).size).toBe(keys.length)
        }
      }),
      { numRuns: 300 },
    )
  })

  it('never takes the Worker draft as the saved OS Config', () => {
    let m = initialAuthoring({ name: 'demo', board: 'pi/4', draftRevision: 3n })
    m = authoringReducer(m, {
      type: 'state',
      state: {
        workspace: { name: 'demo', board: 'virt/qemu' },
        committedRevision: 9n,
        activeDraftRevision: 5n,
      },
    })
    expect(m.committed.board).toBe('pi/4')
    expect(m.committedRevision).toBe(3n)
    expect(m.workspace.board).toBe('pi/4')
    // A clean draft takes the Worker's revision, so the next edit outranks it.
    expect(m.draftRevision).toBe(5n)
    expect(m.dirty).toBe(false)
  })

  it('makes a new project draft from an import past the Worker revision', () => {
    let m = initialAuthoring()
    m = authoringReducer(m, {
      type: 'imported',
      replace: true,
      name: 'Garage Pi',
      state: {
        workspace: {
          name: 'os-1',
          skiffosSourceKey: 'git/repo/skiffos',
          skiffosRevision: 'a'.repeat(40),
        },
        activeDraftRevision: 2n,
      },
    })
    expect(m.workspace.name).toBe('Garage Pi')
    expect(m.workspace.skiffosSourceKey).toBe('git/repo/skiffos')
    expect(m.draftRevision).toBe(3n)
    expect(m.dirty).toBe(true)
    expect(m.solve.state?.case).toBe('running')
    expect(canBuild(m)).toBe(false)
  })

  it('resends a changed draft after a reloading import', () => {
    let m = initialAuthoring({ name: 'demo', draftRevision: 4n })
    m = authoringReducer(m, { type: 'editSymbol', edit: edit(1, false) })
    m = authoringReducer(m, {
      type: 'imported',
      replace: false,
      state: { workspace: { name: 'demo' }, activeDraftRevision: 4n },
    })
    expect(m.draftRevision).toBe(5n)
    expect(m.edits).toHaveLength(1)
    expect(m.solve.state?.case).toBe('running')
  })

  it('saves a verified draft and drops a late answer', () => {
    let m = initialAuthoring({ name: 'demo' })
    m = authoringReducer(m, { type: 'editSymbol', edit: edit(1, false) })
    const first = m.draftRevision
    m = authoringReducer(m, { type: 'editSymbol', edit: edit(0, false) })
    // The answer for the first edit arrives after the second edit.
    m = authoringReducer(m, { type: 'solved', state: resolved(first, true) })
    expect(m.solve.state?.case).toBe('running')
    expect(canSave(m)).toBe(false)
    m = authoringReducer(m, {
      type: 'solved',
      state: resolved(m.draftRevision, false),
    })
    expect(canSave(m)).toBe(false)
    m = authoringReducer(m, {
      type: 'solved',
      state: resolved(m.draftRevision, true),
    })
    expect(canSave(m)).toBe(true)
    expect(canBuild(m)).toBe(false)
    m = authoringReducer(m, { type: 'saveRequested' })
    expect(m.save.kind).toBe('saving')
    m = authoringReducer(m, {
      type: 'saveSettled',
      revision: m.draftRevision,
      response: {
        saved: true,
        state: {
          committedRevision: 1n,
          workspace: { ...m.workspace, draftRevision: 1n },
        },
      },
    })
    expect(m.dirty).toBe(false)
    expect(m.edits).toEqual([])
    expect(m.baseRevision).toBe(1n)
    expect(canBuild(m)).toBe(true)
  })

  // resolvedDraft edits a saved OS Config at revision 4 and resolves it.
  const resolvedDraft = () => {
    let m = initialAuthoring({ name: 'demo', board: 'pi/4', draftRevision: 4n })
    m = authoringReducer(m, { type: 'editSymbol', edit: edit(1, false) })
    return authoringReducer(m, {
      type: 'solved',
      state: resolved(m.draftRevision, true),
    })
  }
  const remoteSave = (m: AuthoringModel) =>
    authoringReducer(m, {
      type: 'saved',
      workspace: { ...m.committed, board: 'virt/qemu', draftRevision: 5n },
    })

  it('keeps a changed draft fenced on its base when someone else saves', () => {
    let m = remoteSave(resolvedDraft())
    expect(m.committedRevision).toBe(5n)
    expect(m.baseRevision).toBe(4n)
    expect(isBehind(m)).toBe(true)
    // Save stays off while behind, even with a verified answer.
    expect(m.solve.state?.case).toBe('resolved')
    expect(canSave(m)).toBe(false)
    expect(authoringReducer(m, { type: 'saveRequested' })).toBe(m)
    // A save already in flight keeps the fence it sent.
    let s = authoringReducer(resolvedDraft(), { type: 'saveRequested' })
    s = remoteSave(s)
    expect(s.baseRevision).toBe(4n)
    m = authoringReducer(m, { type: 'resolveRequested' })
    expect(m.baseRevision).toBe(4n)
  })

  it('keeps my changes over a newer save by moving the fence and resolving', () => {
    let m = remoteSave(resolvedDraft())
    m = authoringReducer(m, { type: 'keepMine' })
    expect(m.baseRevision).toBe(5n)
    expect(isBehind(m)).toBe(false)
    expect(m.edits).toHaveLength(1)
    expect(m.workspace.board).toBe('pi/4')
    // Save waits for the Worker to resolve the draft against the newer save.
    expect(m.solve.state?.case).toBe('running')
    expect(canSave(m)).toBe(false)
    m = authoringReducer(m, {
      type: 'solved',
      state: resolved(m.draftRevision, true),
    })
    expect(canSave(m)).toBe(true)
  })

  it('takes the newer save on discard', () => {
    let m = remoteSave(resolvedDraft())
    m = authoringReducer(m, { type: 'discard' })
    expect(m.dirty).toBe(false)
    expect(m.baseRevision).toBe(5n)
    expect(m.workspace.board).toBe('virt/qemu')
  })

  it('follows a remote save while the draft is clean', () => {
    let m = initialAuthoring({ name: 'demo', board: 'pi/4', draftRevision: 4n })
    m = remoteSave(m)
    expect(m.baseRevision).toBe(5n)
    expect(m.workspace.board).toBe('virt/qemu')
    expect(isBehind(m)).toBe(false)
    expect(authoringReducer(m, { type: 'keepMine' })).toBe(m)
  })
})

describe('solveStageText', () => {
  it('words Worker stage slugs and keeps sentences', () => {
    expect(solveStageText('resolving-kconfig')).toBe(
      'reading the Kconfig options',
    )
    expect(solveStageText('merging-layers')).toBe('merging layers')
    expect(solveStageText('Waiting for a Worker')).toBe('Waiting for a Worker')
  })
})

describe('layerPlanStale', () => {
  it('marks the plan stale only while a newer draft is unresolved', () => {
    const plan = { planDigest: 'p' }
    const at = (c: 'idle' | 'running' | 'resolved' | 'failed') =>
      layerPlanStale({
        ...initialAuthoring(),
        layerPlan: plan,
        solve: {
          draftRevision: 1n,
          state: { case: c, value: {} },
        } as SolveState,
      })
    expect(at('idle')).toBe(false)
    expect(at('resolved')).toBe(false)
    expect(at('running')).toBe(true)
    expect(at('failed')).toBe(true)
    expect(layerPlanStale(initialAuthoring())).toBe(false)
  })
})
