import { describe, expect, it } from 'vitest'

import {
  RunPhase,
  type BuildRunRecord,
} from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'

import { buildRunReducer, type BuildRunModel } from './build-run.js'
import { buildSnap } from './build-fixtures.js'
import {
  readRecord,
  recordBlock,
  recordModel,
  recordPhase,
  recordPresses,
  type ParentAccess,
} from './build-run-record.js'

const runSpace = 'space-run'
const key = 'os/build/run/run-1'

function record(extra?: Partial<BuildRunRecord>): BuildRunRecord {
  return {
    runId: 'run-1',
    parentSpaceId: 'space-parent',
    childSpaceId: runSpace,
    jobKey: 'job-1',
    workspaceKey: 'os/workspace/lab',
    workspaceRevision: 4n,
    planDigest: 'plan-1',
    deviceKey: 'device/lab',
    ...extra,
  }
}

describe('readRecord', () => {
  it('accepts a record of this run Space at its own key', () => {
    expect(readRecord(record(), key, runSpace)).toEqual({
      kind: 'ok',
      rec: record(),
    })
  })

  it('reports an object with no record as missing', () => {
    expect(readRecord(null, key, runSpace)).toEqual({ kind: 'missing' })
  })

  it.each([
    ['another key', record(), 'os/build/run/run-2', runSpace],
    ['another run Space', record(), key, 'space-other'],
    ['no parent', record({ parentSpaceId: '' }), key, runSpace],
    ['itself as parent', record({ parentSpaceId: runSpace }), key, runSpace],
    ['no run id', record({ runId: '' }), 'os/build/run/', runSpace],
  ])('refuses a record with %s', (_, rec, k, space) => {
    expect(readRecord(rec, k, space).kind).toBe('refused')
  })
})

describe('recordModel', () => {
  it('starts connecting from the record, never succeeded', () => {
    const m = recordModel(record())
    expect(m.ref?.runId).toBe('run-1')
    expect(recordPhase(m, record(), 'writer', true)).toBe('connecting')
  })

  it('reads connecting while the parent Space mounts, then unreachable', () => {
    const m = recordModel(record())
    expect(recordPhase(m, record(), 'pending', false)).toBe('connecting')
    expect(recordPhase(m, record(), 'none', false)).toBe('unreachable')
  })

  it('keeps a canceled record canceled whatever the service says', () => {
    const rec = record({ canceled: true, cancelReason: 'stop' })
    const m = buildRunReducer(recordModel(rec), {
      type: 'snapshot',
      snapshot: buildSnap(RunPhase.RUNNING),
    })
    expect(recordPhase(m, rec, 'writer', true)).toBe('canceled')
    expect(recordPresses(m, 'canceled', rec, 'writer', true).size).toBe(0)
  })
})

describe('recordBlock', () => {
  it('names the OS Editor for plan, start and copy', () => {
    expect(recordBlock(record(), 'writer')).toContain('OS Editor')
    expect(recordBlock(record(), 'reader')).toContain('not cancel')
    expect(recordBlock(record(), 'none', 'gone')).toContain(': gone')
  })
})

// The exhaustive sweep checks BuildRunRecord.tla's invariants on the code:
// every access, service, record and service snapshot the viewer can meet.
describe('record viewer invariants', () => {
  const accesses: ParentAccess[] = ['pending', 'none', 'reader', 'writer']
  const phases = Object.values(RunPhase).filter(
    (p): p is RunPhase => typeof p === 'number',
  )
  const live = new Set([
    'connecting',
    'planning',
    'starting',
    'running',
    'verifying',
    'canceling',
  ])
  const models: [string, BuildRunModel][] = []
  for (const canceled of [false, true]) {
    const rec = record({ canceled })
    const base = recordModel(rec)
    models.push(['unwatched', base])
    models.push([
      'lost',
      buildRunReducer(base, { type: 'watchLost', message: 'gone' }),
    ])
    for (const phase of phases)
      for (const outputsVerified of [false, true]) {
        const m = buildRunReducer(base, {
          type: 'snapshot',
          snapshot: buildSnap(phase, { outputsVerified }),
        })
        models.push([`${phase}/${outputsVerified}`, m])
        models.push([
          `${phase}/${outputsVerified}/cancel`,
          buildRunReducer(m, { type: 'cancelRequested' }),
        ])
      }
  }

  for (const canceled of [false, true])
    for (const access of accesses)
      for (const service of [false, true])
        it(`holds for canceled=${canceled} ${access} service=${service}`, () => {
          const rec = record({ canceled })
          for (const [, m] of models) {
            const phase = recordPhase(m, rec, access, service)
            const presses = recordPresses(m, phase, rec, access, service)
            // SuccessOnlyVerified
            if (phase === 'succeeded') {
              expect(m.run?.phase).toBe(RunPhase.SUCCEEDED)
              expect(m.run?.outputsVerified).toBe(true)
            }
            // CanceledRecordSticks
            if (canceled) expect(phase).toBe('canceled')
            // NoLivePhaseUnwatched
            // A mounting parent Space reads connecting and nothing more.
            if (!service)
              expect(
                live.has(phase) &&
                  !(access === 'pending' && phase === 'connecting'),
              ).toBe(false)
            // Plan, start and copy stay in the OS Editor.
            expect(presses.has('plan')).toBe(false)
            expect(presses.has('start')).toBe(false)
            expect(presses.has('promote')).toBe(false)
            // OnlyWritersCancel and StrangerOnlyReads
            if (presses.has('cancel')) {
              expect(access).toBe('writer')
              expect(service).toBe(true)
            }
            if (access === 'none' || access === 'pending' || !service)
              expect(presses.size).toBe(0)
            // EveryShownActionWorks
            if (presses.has('cancel'))
              expect(
                buildRunReducer(m, { type: 'cancelRequested' }).request.kind,
              ).toBe('canceling')
            if (presses.has('files'))
              expect(
                buildRunReducer(m, { type: 'filesRequested' }).files.kind,
              ).toBe('reading')
          }
        })
})
