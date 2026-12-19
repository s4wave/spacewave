import { describe, expect, it } from 'vitest'

import { SourceSlot } from '@go/github.com/s4wave/spacewave/os/sources/service/service.pb.js'
import { SystemSourceProviderKind as Kind } from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'

import {
  canApply,
  initialSources,
  providerProblem,
  sourcesReducer,
  type SourcesEvent,
  type SourcesModel,
} from './sources-model.js'

const debian = {
  provider: Kind.DEBIAN,
  snapshotInput: { objectKey: 'unixfs/debian', pin: 'ab'.repeat(32) },
}

// run applies events in order from the model of a World saved at
// revision 4, as useSystemSources reports it before any proposal.
function run(...events: SourcesEvent[]): SourcesModel {
  return events.reduce(
    sourcesReducer,
    sourcesReducer(initialSources, { type: 'saved', revision: 4n }),
  )
}

const propose: SourcesEvent = {
  type: 'proposed',
  slot: SourceSlot.BASE_ROOT,
  candidate: debian,
  restore: false,
  revision: 4n,
}

describe('sourcesReducer', () => {
  it('drops a preview answer for an older proposal', () => {
    const m = run(propose, propose, {
      type: 'previewed',
      seq: 1,
      preview: { candidateProvider: Kind.DEBIAN },
    })
    expect(m.change?.seq).toBe(2)
    expect(m.change?.step.kind).toBe('previewing')
  })

  it('applies only a preview with no blocking error', () => {
    const blocked = run(
      propose,
      { type: 'previewed', seq: 1, preview: { blockingErrors: ['no s4fs'] } },
      { type: 'applyRequested', seq: 1 },
    )
    expect(blocked.change?.step.kind).toBe('previewed')
    expect(canApply(blocked.change!)).toBe(false)

    const open = run(
      propose,
      { type: 'previewed', seq: 1, preview: {} },
      { type: 'applyRequested', seq: 1 },
    )
    expect(open.change?.step.kind).toBe('applying')
    const done = sourcesReducer(open, {
      type: 'applied',
      seq: 1,
      response: { workspaceRevision: 5n },
    })
    expect(done.change).toBeUndefined()
    expect(done.applied?.workspaceRevision).toBe(5n)
  })

  it('makes a preview stale once the World saves a newer revision', () => {
    const previewed = run(propose, { type: 'previewed', seq: 1, preview: {} })
    const stale = sourcesReducer(previewed, { type: 'saved', revision: 5n })
    expect(stale.change?.step.kind).toBe('stale')
    expect(stale.change?.revision).toBe(5n)
    expect(canApply(stale.change!)).toBe(false)
    // Previewing again fences the next preview on the newer revision.
    const again = sourcesReducer(stale, { type: 'repreview' })
    expect(again.change?.step.kind).toBe('previewing')
    expect(again.change?.seq).toBe(2)
    // A preview in flight restarts for the newer revision.
    const restarted = sourcesReducer(run(propose), {
      type: 'saved',
      revision: 5n,
    })
    expect(restarted.change).toMatchObject({ seq: 2, revision: 5n })
    // The same revision changes nothing.
    expect(sourcesReducer(previewed, { type: 'saved', revision: 4n })).toBe(
      previewed,
    )
  })

  it('reads a refused fence as stale and keeps other refusals retryable', () => {
    const applying = run(
      propose,
      { type: 'previewed', seq: 1, preview: {} },
      { type: 'applyRequested', seq: 1 },
    )
    const fenced = sourcesReducer(applying, {
      type: 'applyFailed',
      seq: 1,
      problem: providerProblem(
        new Error('os/sources/service: workspace revision is stale'),
      ),
    })
    expect(fenced.change?.step.kind).toBe('stale')
    const denied = sourcesReducer(applying, {
      type: 'applyFailed',
      seq: 1,
      problem: providerProblem(
        new Error('os/sources/service: caller is not authorized'),
      ),
    })
    expect(denied.change?.step.kind).toBe('applyFailed')
    expect(canApply(denied.change!)).toBe(true)
    // A save in flight settles by its own answer, not the World's.
    const moved = sourcesReducer(applying, { type: 'saved', revision: 5n })
    expect(moved.change).toBe(applying.change)
    expect(moved.seen).toBe(5n)
  })

  it('goes stale when a save fails after the World moved on', () => {
    const moved = sourcesReducer(
      run(
        propose,
        { type: 'previewed', seq: 1, preview: {} },
        { type: 'applyRequested', seq: 1 },
      ),
      { type: 'saved', revision: 6n },
    )
    const denied = sourcesReducer(moved, {
      type: 'applyFailed',
      seq: 1,
      problem: providerProblem(
        new Error('os/sources/service: caller is not authorized'),
      ),
    })
    expect(denied.change?.step.kind).toBe('stale')
    expect(canApply(denied.change!)).toBe(false)
    const again = sourcesReducer(denied, { type: 'repreview' })
    expect(again.change?.revision).toBe(6n)
  })

  it('reads the World save refusal of a stale fence as stale', () => {
    // ApplyProviderSelection wraps os_workspace.ErrRevisionConflict; this
    // decides only when the hook cannot read the saved revision back.
    const problem = providerProblem(
      new Error(
        'workspace "os/workspace/lab" expected revision 4, actual 6: workspace: revision conflict',
      ),
    )
    expect(problem.kind).toBe('stale')
  })

  it('names a Worker without the sources service', () => {
    expect(providerProblem(new Error('unimplemented')).kind).toBe('unavailable')
  })
})
