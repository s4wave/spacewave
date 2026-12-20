import {
  RunPhase,
  type BuildRunRecord,
  type BuildRunSnapshot,
} from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'

import { buildRunReducer, type BuildRunModel } from './build-run.js'
import { buildSnap } from './build-fixtures.js'
import {
  recordModel,
  recordPhase,
  recordPresses,
  type ParentAccess,
} from './build-run-record.js'
import type { BuildRunRecordViewProps } from './BuildRunRecordViewer.js'
import type { OSHostDevice, OSHostStatus } from './os-host.js'

// Fixtures of the build run viewer for layout tests: one record of run-1
// in each state the viewer draws differently.

/** runRecord is the record of run-1, saved revision 4, in run Space child-1. */
const runRecord: BuildRunRecord = {
  runId: 'run-1',
  parentSpaceId: 'space-parent',
  childSpaceId: 'child-1',
  jobKey: 'job-1',
  workspaceKey: 'os/workspace/lab',
  workspaceRevision: 4n,
  planDigest: 'plan-1',
  inputDigest: 'inputs-1',
  deviceKey: 'device/lab',
  workerKey: 'worker/lab',
  createdAt: new Date('2026-12-19T09:00:00Z'),
}

/** labHost is the run's host, device/lab, as the viewer reads it. */
const labHost: OSHostDevice = {
  key: 'device/lab',
  label: 'Lab workstation',
  peerId: 'peer-lab',
  local: false,
  problem: '',
}

// withHost adds the run's host status to fixture props p.
function withHost(
  p: BuildRunRecordViewProps,
  host: OSHostStatus,
): BuildRunRecordViewProps {
  return p.run ? { ...p, run: { ...p.run, host } } : p
}

/** recordFixtures lists every state the build run viewer draws. */
export const recordFixtures = [
  'loading',
  'missing',
  'refused',
  'reaching',
  'unreachable',
  'running-writer',
  'running-reader',
  'lost',
  'failed',
  'succeeded',
  'canceled',
  'host-unavailable',
] as const

/** RecordFixture names a state the build run viewer draws. */
export type RecordFixture = (typeof recordFixtures)[number]

// followed draws the record's run after snapshots, as access sees it.
function followed(
  rec: BuildRunRecord,
  access: ParentAccess,
  service: boolean,
  snaps: BuildRunSnapshot[],
  lost = false,
  problem?: string,
): BuildRunRecordViewProps {
  let model: BuildRunModel = snaps.reduce(
    (m, snapshot) => buildRunReducer(m, { type: 'snapshot', snapshot }),
    recordModel(rec),
  )
  if (lost)
    model = buildRunReducer(model, {
      type: 'watchLost',
      message: 'the build service closed the watch before the run ended',
    })
  const phase = recordPhase(model, rec, access, service)
  const none = () => {}
  return {
    read: { kind: 'ok', rec },
    run: {
      model,
      phase,
      presses: recordPresses(model, phase, rec, access, service),
      access,
      problem,
      onCancel: none,
      onFiles: none,
      onArtifact: none,
      onReconnect: lost ? none : undefined,
    },
  }
}

/** recordViewProps is the build run viewer's props in fixture f. */
export function recordViewProps(f: RecordFixture): BuildRunRecordViewProps {
  const running = buildSnap(RunPhase.RUNNING)
  switch (f) {
    case 'loading':
      return { read: { kind: 'loading' } }
    case 'missing':
      return { read: { kind: 'missing' } }
    case 'refused':
      return {
        read: {
          kind: 'refused',
          rec: runRecord,
          reason:
            'This run record belongs to another run Space, so its build is not shown here.',
        },
      }
    case 'reaching':
      return followed(runRecord, 'pending', false, [])
    case 'unreachable':
      return followed(
        runRecord,
        'none',
        false,
        [],
        false,
        'you are not in that Space',
      )
    case 'running-writer':
      return withHost(followed(runRecord, 'writer', true, [running]), {
        kind: 'ready',
        host: labHost,
        connection: { client: undefined, released: false } as never,
      })
    case 'running-reader':
      return followed(runRecord, 'reader', true, [running])
    case 'lost':
      return followed(runRecord, 'writer', true, [], true)
    case 'failed':
      return followed(runRecord, 'reader', true, [
        buildSnap(RunPhase.FAILED, {
          failureReason: 'busybox failed to compile',
        }),
      ])
    case 'succeeded':
      return followed(runRecord, 'writer', true, [
        buildSnap(RunPhase.SUCCEEDED, { outputsVerified: true }),
      ])
    case 'canceled':
      return followed(
        {
          ...runRecord,
          canceled: true,
          cancelReason: 'Canceled in the OS Editor',
        },
        'writer',
        true,
        [running],
      )
    case 'host-unavailable':
      // The run's host went offline: the run stays on it, unreachable.
      return withHost(followed(runRecord, 'writer', false, [running]), {
        kind: 'unavailable',
        host: { ...labHost, problem: 'Lab workstation is offline.' },
      })
  }
}
