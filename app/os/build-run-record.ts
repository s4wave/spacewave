import {
  RunPhase,
  type BuildRunRecord,
  type BuildRunSnapshot,
} from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'

import {
  buildPhase,
  buildPresses,
  initialBuildRun,
  refOf,
  type BuildPhase,
  type BuildPress,
  type BuildRunModel,
} from './build-run.js'

// The build run viewer, as BuildRunRecord.tla specifies it. The run Space
// holds one BuildRunRecord at os/build/run/<run_id>; the OS build service
// of the OS Config's Space, which the record names as its parent, owns the
// run's phase, its verified outputs and the presses it accepts. This model
// checks the record, seeds the Build view with the record's facts and
// derives the phase and presses; buildRunReducer follows the run from
// there. Succeeded comes only from the service's verified outputs.

/** runRecordPrefix is the run Space World key prefix of BuildRunRecords. */
const runRecordPrefix = 'os/build/run/'

/** RecordRead is the read of the record the viewer opened. */
export type RecordRead =
  | { kind: 'loading' }
  | { kind: 'missing' }
  | { kind: 'failed'; message: string }
  // refused is a record that fails its checks: it shows no run and no press.
  | { kind: 'refused'; rec: BuildRunRecord; reason: string }
  | { kind: 'ok'; rec: BuildRunRecord }

/**
 * readRecord checks a decoded record against where it was opened: its key
 * must be os/build/run/<its run_id>, it must belong to this run Space, and
 * it must name the OS Config's Space whose build service answers for it.
 * A record that fails any check is refused, so no service is asked about
 * another Space's run.
 */
export function readRecord(
  rec: BuildRunRecord | null,
  objectKey: string,
  spaceId: string,
): RecordRead {
  if (!rec) return { kind: 'missing' }
  const runId = rec.runId ?? ''
  const refuse = (reason: string): RecordRead => ({
    kind: 'refused',
    rec,
    reason,
  })
  if (!runId || objectKey !== runRecordPrefix + runId)
    return refuse(
      `This object is stored at ${objectKey}, but its run record names run ${runId || 'none'}.`,
    )
  if (!rec.childSpaceId || rec.childSpaceId !== spaceId)
    return refuse(
      'This run record belongs to another run Space, so its build is not shown here.',
    )
  if (!rec.parentSpaceId || rec.parentSpaceId === spaceId)
    return refuse(
      'This run record names no OS Config Space, so no build service can answer for it.',
    )
  return { kind: 'ok', rec }
}

/**
 * recordSnapshot is the Build view's run before the service answers: the
 * record's facts with an unknown phase, or Canceled for a record the
 * service persisted as canceled. It never reads Succeeded.
 */
function recordSnapshot(rec: BuildRunRecord): BuildRunSnapshot {
  const canceled = rec.canceled ?? false
  return {
    runId: rec.runId,
    childSpaceId: rec.childSpaceId,
    jobKey: rec.jobKey,
    workspaceKey: rec.workspaceKey,
    workspaceRevision: rec.workspaceRevision,
    planDigest: rec.planDigest,
    inputDigest: rec.inputDigest,
    mode: rec.mode,
    deviceKey: rec.deviceKey,
    workerKey: rec.workerKey,
    preview: rec.preview,
    phase: canceled ? RunPhase.CANCELED : RunPhase.UNKNOWN,
    failureReason: canceled ? rec.cancelReason : undefined,
    outcome: canceled
      ? { case: 'canceled', value: { reason: rec.cancelReason } }
      : undefined,
  }
}

/** recordModel is the Build view model of a record nobody watched yet. */
export function recordModel(rec: BuildRunRecord): BuildRunModel {
  const run = recordSnapshot(rec)
  return { ...initialBuildRun, ref: refOf(run), run }
}

/**
 * ParentAccess is what the parent Space lets this person do: pending while
 * it mounts and its sharing snapshot loads, none when it cannot be
 * reached, then reader or writer as app/space/permissions.ts decides.
 */
export type ParentAccess = 'pending' | 'none' | 'reader' | 'writer'

/**
 * recordPhase derives what the person reads, as BuildRunRecord.tla's
 * Phase: a canceled record reads Canceled whatever the service reports;
 * while the parent Space mounts the run reads connecting; without the
 * parent's build service it reads unreachable, never a live phase nobody
 * watches; a run the watch never answered for reads unreachable once the
 * watch stopped.
 */
export function recordPhase(
  m: BuildRunModel,
  rec: BuildRunRecord,
  access: ParentAccess,
  service: boolean,
): BuildPhase {
  if (rec.canceled ?? false) return 'canceled'
  if (!service) return access === 'pending' ? 'connecting' : 'unreachable'
  const phase = buildPhase(m, rec.workspaceRevision ?? 0n)
  if (phase === 'connecting' && m.watchLost) return 'unreachable'
  return phase
}

/**
 * recordPresses lists the presses that work now, as BuildRunRecord.tla's
 * Shown: Cancel for a writer of the parent Space on a live run, and the
 * verified file list. Plan, Start and copying images belong to the OS
 * Editor of the parent Space and never show here.
 */
export function recordPresses(
  m: BuildRunModel,
  phase: BuildPhase,
  rec: BuildRunRecord,
  access: ParentAccess,
  service: boolean,
): Set<BuildPress> {
  const live = service && (access === 'reader' || access === 'writer')
  const out = buildPresses(m, phase, {
    service: live,
    writer: access === 'writer' && !(rec.canceled ?? false),
    saved: false,
    deviceKey: '',
  })
  out.delete('promote')
  return out
}

/** recordBlock says where this run's other controls live, and why. */
export function recordBlock(
  rec: BuildRunRecord,
  access: ParentAccess,
  problem?: string,
): string {
  const where = `Plan, start and copy images of ${rec.workspaceKey || 'this OS Config'} in the OS Editor of its Space.`
  switch (access) {
    case 'pending':
      return `Reaching the OS Config's Space. ${where}`
    case 'none':
      return `Could not reach the OS Config's Space${problem ? `: ${problem}` : ''}. Join that Space to follow this build. The run record's facts are shown below.`
    case 'reader':
      return `You can follow this build but not cancel it. ${where}`
    case 'writer':
      return where
  }
}
