import { describe, expect, it } from 'vitest'

import {
  BuildMode,
  RunPhase,
  type BuildRunSnapshot,
} from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'

import {
  buildPhase,
  buildPresses,
  buildRunReducer,
  durationText,
  initialBuildRun,
  planBlock,
  planRequest,
  promoteFailure,
  promoteGranted,
  promoteTarget,
  runArtifacts,
  type BuildGate,
  type BuildRunEvent,
  type BuildRunModel,
} from './build-run.js'

const gate: BuildGate = {
  service: true,
  writer: true,
  saved: true,
  deviceKey: 'device/lab',
}

function run(phase: RunPhase, extra?: Partial<BuildRunSnapshot>) {
  return {
    runId: 'run-1',
    childSpaceId: 'child-1',
    jobKey: 'job-1',
    workspaceKey: 'os/workspace/lab',
    workspaceRevision: 4n,
    planDigest: 'plan-1',
    phase,
    ...extra,
  } satisfies BuildRunSnapshot
}

function apply(...events: BuildRunEvent[]): BuildRunModel {
  return events.reduce(buildRunReducer, initialBuildRun)
}

// planned is a model showing a planned run of saved revision 4.
function planned(): BuildRunModel {
  const m = apply({
    type: 'planRequested',
    request: planRequest(
      'os/workspace/lab',
      4n,
      { deviceKey: 'device/lab', mode: BuildMode.GRAPH },
      undefined,
    ),
  })
  return buildRunReducer(m, {
    type: 'planned',
    seq: m.seq,
    snapshot: run(RunPhase.PLANNED),
  })
}

describe('buildRunReducer', () => {
  it('plans the saved revision and starts only a fresh plan', () => {
    const m = planned()
    expect(m.ref).toEqual({
      runId: 'run-1',
      childSpaceId: 'child-1',
      jobKey: 'job-1',
    })
    expect(buildPhase(m, 4n)).toBe('planned')
    expect([...buildPresses(m, 'planned', gate)].sort()).toEqual([
      'plan',
      'start',
    ])

    // A save after planning makes the plan outdated: no Start, plan again.
    expect(buildPhase(m, 5n)).toBe('outdated')
    expect(buildPresses(m, 'outdated', gate).has('start')).toBe(false)
    expect(buildPresses(m, 'outdated', gate).has('plan')).toBe(true)
  })

  it('drops an answer for an older press', () => {
    const m = apply({ type: 'planRequested', request: {} })
    const late = buildRunReducer(m, {
      type: 'planned',
      seq: m.seq + 7,
      snapshot: run(RunPhase.PLANNED),
    })
    expect(late).toBe(m)
    expect(buildPhase(late, 4n)).toBe('planning')
  })

  it('starts over on another host and drops the old host answers', () => {
    const m = apply({ type: 'planRequested', request: {} })
    const moved = buildRunReducer(m, { type: 'hostChanged' })
    expect(moved.ref).toBeUndefined()
    expect(moved.request).toEqual({ kind: 'none' })
    expect(moved.seq).toBe(m.seq + 1)

    // The plan answer the old host sends after the switch is dropped.
    const late = buildRunReducer(moved, {
      type: 'planned',
      seq: m.seq,
      snapshot: run(RunPhase.PLANNED),
    })
    expect(late).toBe(moved)

    // A shown run is forgotten too: it lives on the host that ran it.
    expect(
      buildRunReducer(planned(), { type: 'hostChanged' }).ref,
    ).toBeUndefined()
  })

  it('keeps an ended run ended when a late start answer arrives', () => {
    let m = buildRunReducer(planned(), {
      type: 'startRequested',
      savedRevision: 4n,
    })
    const seq = m.seq
    m = buildRunReducer(m, {
      type: 'snapshot',
      snapshot: run(RunPhase.FAILED, {
        outcome: { case: 'failed', value: { reason: 'gcc exited 1' } },
      }),
    })
    m = buildRunReducer(m, {
      type: 'started',
      seq,
      snapshot: run(RunPhase.RUNNING),
    })
    expect(buildPhase(m, 4n)).toBe('failed')
    expect(m.request.kind).toBe('none')
  })

  it('reads success only with verified outputs', () => {
    const m = buildRunReducer(planned(), {
      type: 'snapshot',
      snapshot: run(RunPhase.SUCCEEDED),
    })
    expect(buildPhase(m, 4n)).toBe('verifying')
    // A SUCCEEDED run cannot be canceled, so Cancel stays off.
    expect(buildPresses(m, 'verifying', gate).size).toBe(0)
    expect(buildRunReducer(m, { type: 'cancelRequested' })).toBe(m)
    expect(buildRunReducer(m, { type: 'filesRequested' })).toBe(m)

    const v = buildRunReducer(m, {
      type: 'snapshot',
      snapshot: run(RunPhase.SUCCEEDED, { outputsVerified: true }),
    })
    expect(buildPhase(v, 4n)).toBe('succeeded')
    expect([...buildPresses(v, 'succeeded', gate)].sort()).toEqual([
      'files',
      'plan',
      'promote',
    ])
  })

  it('fences Start to the saved revision the plan built', () => {
    const m = planned()
    // A save the plan does not include refuses Start in the reducer too.
    expect(
      buildRunReducer(m, { type: 'startRequested', savedRevision: 5n }),
    ).toBe(m)
    const s = buildRunReducer(m, { type: 'startRequested', savedRevision: 4n })
    expect(s.request).toMatchObject({
      kind: 'starting',
      runId: 'run-1',
      planDigest: 'plan-1',
      expectedRevision: 4n,
    })
  })

  it('never moves a run back a phase or offers Start twice', () => {
    let m = buildRunReducer(planned(), {
      type: 'startRequested',
      savedRevision: 4n,
    })
    m = buildRunReducer(m, {
      type: 'started',
      seq: m.seq,
      snapshot: run(RunPhase.RUNNING),
    })
    // The watch's planned snapshot from before Start arrives late.
    const late = buildRunReducer(m, {
      type: 'snapshot',
      snapshot: run(RunPhase.PLANNED),
    })
    expect(late.run?.phase).toBe(RunPhase.RUNNING)
    expect(buildPhase(late, 4n)).toBe('running')
    expect(buildPresses(late, 'running', gate).has('start')).toBe(false)

    // Verifying then a late running snapshot keeps verifying.
    m = buildRunReducer(late, {
      type: 'snapshot',
      snapshot: run(RunPhase.VERIFYING),
    })
    m = buildRunReducer(m, {
      type: 'snapshot',
      snapshot: run(RunPhase.RUNNING),
    })
    expect(buildPhase(m, 4n)).toBe('verifying')
  })

  it('clears a lost watch on any snapshot of the run shown', () => {
    let m = buildRunReducer(planned(), {
      type: 'snapshot',
      snapshot: run(RunPhase.VERIFYING),
    })
    m = buildRunReducer(m, { type: 'watchLost', message: 'stream reset' })
    expect(m.watchLost).toBe('stream reset')
    m = buildRunReducer(m, {
      type: 'snapshot',
      snapshot: run(RunPhase.RUNNING),
    })
    expect(m.watchLost).toBeUndefined()
    expect(buildPhase(m, 4n)).toBe('verifying')
  })

  it('drops a snapshot of another run', () => {
    const m = planned()
    const other = buildRunReducer(m, {
      type: 'snapshot',
      snapshot: run(RunPhase.RUNNING, { runId: 'run-2' }),
    })
    expect(other).toBe(m)
  })

  it('reconnects a remembered run and offers Plan once its watch fails', () => {
    let m = apply({
      type: 'restored',
      ref: { runId: 'run-1', childSpaceId: 'child-1', jobKey: 'job-1' },
    })
    expect(buildPhase(m, 4n)).toBe('connecting')
    expect(buildPresses(m, 'connecting', gate).size).toBe(0)
    m = buildRunReducer(m, { type: 'watchLost', message: 'stream reset' })
    // A run the watch cannot reach is unreachable, never Not built.
    expect(buildPhase(m, 4n)).toBe('unreachable')
    expect(buildPresses(m, 'unreachable', gate).has('plan')).toBe(true)
    m = buildRunReducer(m, {
      type: 'snapshot',
      snapshot: run(RunPhase.RUNNING),
    })
    expect(m.watchLost).toBeUndefined()
    expect([...buildPresses(m, 'running', gate)]).toEqual(['cancel'])
  })

  it('cancels a live run and keeps the refusal of a press', () => {
    let m = buildRunReducer(planned(), {
      type: 'snapshot',
      snapshot: run(RunPhase.RUNNING),
    })
    m = buildRunReducer(m, { type: 'cancelRequested' })
    expect(buildPhase(m, 4n)).toBe('canceling')
    m = buildRunReducer(m, {
      type: 'requestFailed',
      seq: m.seq,
      message: 'write denied',
    })
    expect(m.problem).toBe('write denied')
    expect(buildPhase(m, 4n)).toBe('running')
  })

  it('pins the run Space a restored run acts on for Cancel and Copy', () => {
    const ref = { runId: 'run-1', childSpaceId: 'child-1', jobKey: 'job-1' }
    let m = buildRunReducer(initialBuildRun, { type: 'restored', ref })
    // A snapshot that leaves out the run Space keeps the remembered one.
    m = buildRunReducer(m, {
      type: 'snapshot',
      snapshot: run(RunPhase.RUNNING, { childSpaceId: '' }),
    })
    m = buildRunReducer(m, { type: 'cancelRequested' })
    expect(m.request).toEqual({ kind: 'canceling', seq: 1, ref })
    m = buildRunReducer(m, { type: 'requestFailed', seq: 1, message: 'gone' })
    m = buildRunReducer(m, {
      type: 'snapshot',
      snapshot: run(RunPhase.SUCCEEDED, {
        childSpaceId: '',
        outputsVerified: true,
      }),
    })
    m = buildRunReducer(m, { type: 'promoteRequested', target: 't' })
    expect(m.promotion).toEqual({
      kind: 'promoting',
      seq: 2,
      target: 't',
      ref,
      artifact: '',
    })
  })

  it('promotes once and states a failed copy', () => {
    let m = buildRunReducer(planned(), {
      type: 'snapshot',
      snapshot: run(RunPhase.SUCCEEDED, { outputsVerified: true }),
    })
    m = buildRunReducer(m, {
      type: 'promoteRequested',
      target: 'os/workspace/lab/images',
    })
    expect(buildPresses(m, 'succeeded', gate).has('promote')).toBe(false)
    m = buildRunReducer(m, {
      type: 'promoteFailed',
      seq: m.seq,
      message: 'target not granted',
    })
    expect(m.promotion).toEqual({
      kind: 'failed',
      message: 'target not granted',
    })
    expect(buildPresses(m, 'succeeded', gate).has('promote')).toBe(true)
  })
})

describe('role outputs', () => {
  // verified is a succeeded run that handed off two system source roles.
  function verified(): BuildRunModel {
    return buildRunReducer(planned(), {
      type: 'snapshot',
      snapshot: run(RunPhase.SUCCEEDED, {
        outputsVerified: true,
        artifacts: [
          { name: 'images', entryCount: 2 },
          { name: 'pkg:busybox', entryCount: 9 },
          { name: 'role:base_root', entryCount: 40 },
          { name: 'role:kernel', entryCount: 1 },
        ],
        outcome: {
          case: 'succeeded',
          value: { primaryOutputTree: 'images', verifiedArtifactCount: 4 },
        },
      }),
    })
  }

  it('lists the images first, then each role, never package trees', () => {
    expect(
      runArtifacts(verified().run).map((a) => [a.artifact, a.label, a.noun]),
    ).toEqual([
      ['', 'Images (images)', 'images'],
      ['role:base_root', 'Base root', 'base root'],
      ['role:kernel', 'Kernel', 'kernel'],
    ])
    expect(runArtifacts(undefined).map((a) => a.artifact)).toEqual([''])
  })

  it('copies each role to its own key and refuses any other tree', () => {
    const ws = 'os/workspace/lab'
    expect(promoteTarget(ws)).toBe('os/workspace/lab/images')
    expect(promoteTarget(ws, 'role:base_root')).toBe(
      'os/workspace/lab/roles/base_root',
    )
    expect(promoteTarget(ws, 'pkg:busybox')).toBeUndefined()
    expect(promoteTarget(ws, 'role:../x')).toBeUndefined()
    expect(promoteTarget(ws, 'role:')).toBeUndefined()
  })

  it('copies only to a key the run was planned with', () => {
    const run = { promoteTargets: ['os/workspace/lab/images'] }
    expect(promoteGranted(run, 'os/workspace/lab/images')).toBe(true)
    expect(promoteGranted(run, 'os/workspace/lab/roles/kernel')).toBe(false)
    expect(promoteGranted(run, undefined)).toBe(false)
    expect(promoteGranted({}, 'os/workspace/lab/images')).toBe(false)
    expect(promoteGranted(undefined, 'os/workspace/lab/images')).toBe(false)
  })

  it('grants role targets only to a plan whose run hands roles off', () => {
    const choice = { deviceKey: 'device/lab', mode: BuildMode.GRAPH }
    expect(
      planRequest('os/workspace/lab', 4n, choice, undefined).promoteTargets,
    ).toEqual(['os/workspace/lab/images'])
    const roles = planRequest(
      'os/workspace/lab',
      4n,
      choice,
      undefined,
      true,
    ).promoteTargets
    expect(roles).toContain('os/workspace/lab/images')
    expect(roles).toContain('os/workspace/lab/roles/base_root')
    expect(roles).toContain('os/workspace/lab/roles/kernel')
    expect(roles).toHaveLength(8)
  })

  it('reads and copies the tree shown, and drops a read of the last one', () => {
    let m = buildRunReducer(verified(), { type: 'filesRequested' })
    const late = m.seq
    m = buildRunReducer(m, { type: 'artifactChosen', artifact: 'role:kernel' })
    expect(m.artifact).toBe('role:kernel')
    expect(m.files).toEqual({ kind: 'none' })
    // The images read answers after the switch; the kernel view drops it.
    m = buildRunReducer(m, {
      type: 'filesRead',
      seq: late,
      manifest: { name: 'images', entries: [] },
      verified: true,
    })
    expect(m.files).toEqual({ kind: 'none' })
    m = buildRunReducer(m, { type: 'filesRequested' })
    expect(m.files).toMatchObject({ kind: 'reading', artifact: 'role:kernel' })
    m = buildRunReducer(m, {
      type: 'promoteRequested',
      target: 'os/workspace/lab/roles/kernel',
    })
    expect(m.promotion).toMatchObject({
      kind: 'promoting',
      artifact: 'role:kernel',
      target: 'os/workspace/lab/roles/kernel',
    })
  })

  it('keeps the tree a copy in flight copies, then drops its result', () => {
    let m = buildRunReducer(verified(), {
      type: 'artifactChosen',
      artifact: 'role:base_root',
    })
    m = buildRunReducer(m, { type: 'promoteRequested', target: 't' })
    const copying = m
    expect(buildRunReducer(m, { type: 'artifactChosen', artifact: '' })).toBe(
      copying,
    )
    m = buildRunReducer(m, { type: 'promoted', seq: m.seq })
    expect(m.promotion).toEqual({ kind: 'promoted', target: 't' })
    m = buildRunReducer(m, { type: 'artifactChosen', artifact: '' })
    expect(m.promotion).toEqual({ kind: 'none' })
    expect(buildPresses(m, 'succeeded', gate).has('promote')).toBe(true)
  })

  it('tells a person to plan again when the run has no grant', () => {
    expect(
      promoteFailure(
        'promote grant missing for parent key "os/workspace/lab/roles/kernel"',
      ),
    ).toMatch(/Plan the build again/)
    expect(promoteFailure('disk full')).toBe('disk full')
  })

  it('shows the images again for a new run', () => {
    let m = buildRunReducer(verified(), {
      type: 'artifactChosen',
      artifact: 'role:kernel',
    })
    // A snapshot of another run is not the run shown.
    m = buildRunReducer(m, {
      type: 'snapshot',
      snapshot: run(RunPhase.PLANNED, { runId: 'run-2' }),
    })
    expect(m.artifact).toBe('role:kernel')
    m = buildRunReducer(m, { type: 'planRequested', request: {} })
    m = buildRunReducer(m, {
      type: 'planned',
      seq: m.seq,
      snapshot: run(RunPhase.PLANNED, { runId: 'run-2' }),
    })
    expect(m.artifact).toBe('')
  })
})

describe('build gate', () => {
  it('says why Plan is missing', () => {
    expect(planBlock('none', { ...gate, service: false })).toMatch(
      /OS build service/,
    )
    expect(planBlock('none', { ...gate, writer: false })).toMatch(/watch/)
    expect(planBlock('none', { ...gate, saved: false })).toMatch(/draft/)
    expect(planBlock('none', { ...gate, deviceKey: '' })).toMatch(/OS host/)
    expect(planBlock('none', gate)).toBeUndefined()
    expect(
      buildPresses(initialBuildRun, 'none', { ...gate, writer: false }).size,
    ).toBe(0)
  })

  it('states an unmeasured estimate as Unknown', () => {
    expect(durationText(false, 90n)).toBe('Unknown')
    expect(durationText(undefined)).toBe('Unknown')
    expect(durationText(true, 90n)).toBe('2 min')
  })
})
