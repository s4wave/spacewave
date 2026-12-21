import {
  BuildMode,
  InvalidationReason,
  OperationPhase,
  RunPhase,
  type ArtifactTreeManifest,
  type BuildOperation,
  type BuildRunSnapshot,
  type BuildTaskSnapshot,
  type PlanBuildRequest,
} from '@go/github.com/s4wave/spacewave/os/build/service/service.pb.js'

// The build run of one saved OS Config, as BuildRun.tla specifies it. The OS
// build service owns the run: it plans it into a disposable run Space,
// starts it, watches it and verifies its outputs. This model owns the press
// in flight, the run it shows and what the person asked of that run's files.
// A run reads Succeeded only once the service reports the phase succeeded
// with its outputs verified, never from a plan or start answer.

/** RunRef names a run so a reopened editor can watch it again. */
export interface RunRef {
  runId: string
  childSpaceId: string
  jobKey: string
  // operationKey names the persisted parent-World BuildOperation when known,
  // so a reopened tab resumes watching an in-flight plan or start.
  operationKey?: string
}

/** BuildRequest is the one press waiting on the build service. */
type BuildRequest =
  | { kind: 'none' }
  | { kind: 'planning'; seq: number; request: PlanBuildRequest }
  | {
      kind: 'starting'
      seq: number
      runId: string
      planDigest: string
      // expectedRevision fences Start to the saved revision the plan built.
      expectedRevision: bigint
    }
  // ref pins the run a press acts on, its Space included, so a service that
  // restarted finds the run by its record.
  | { kind: 'canceling'; seq: number; ref: RunRef }

/** ArtifactFiles is the file list of the output tree shown. */
export type ArtifactFiles =
  | { kind: 'none' }
  // artifact pins the tree a read asks for; empty is the run's primary tree.
  | { kind: 'reading'; seq: number; artifact: string }
  | { kind: 'read'; manifest: ArtifactTreeManifest; verified: boolean }
  | { kind: 'failed'; message: string }

/** Promotion copies the verified output tree shown into this Space. */
export type Promotion =
  | { kind: 'none' }
  | {
      kind: 'promoting'
      seq: number
      target: string
      ref: RunRef
      // artifact pins the tree the copy asks for; empty is the primary tree.
      artifact: string
    }
  | { kind: 'promoted'; target: string }
  | { kind: 'failed'; message: string }

/** BuildRunModel is the editor's side of the build run it shows. */
export interface BuildRunModel {
  // seq numbers each request, so an answer to an older one is dropped.
  seq: number
  // ref names the run shown, run is its latest snapshot.
  ref?: RunRef
  run?: BuildRunSnapshot
  // opPhase tracks the persisted BuildOperation phase while planning or starting.
  opPhase?: OperationPhase
  request: BuildRequest
  // problem is why the latest press failed; the next press clears it.
  problem?: string
  // watchLost is set while the run's watch is down and reconnecting.
  watchLost?: string
  // artifact is the output tree shown: empty for the run's primary tree,
  // whose name the service owns, or a role:<role> system source output.
  // files and promotion describe this tree only.
  artifact: string
  files: ArtifactFiles
  promotion: Promotion
}

/** BuildRunEvent is a press, a service answer or a watched snapshot. */
export type BuildRunEvent =
  | { type: 'restored'; ref: RunRef }
  | { type: 'hostChanged' }
  | { type: 'listed'; runs: BuildRunSnapshot[] }
  | {
      type: 'operationUpdated'
      operationKey: string
      operation: BuildOperation
    }
  | { type: 'planRequested'; request: PlanBuildRequest }
  | { type: 'planned'; seq: number; snapshot: BuildRunSnapshot }
  | { type: 'startRequested'; savedRevision: bigint }
  | { type: 'started'; seq: number; snapshot?: BuildRunSnapshot }
  | { type: 'cancelRequested' }
  | { type: 'canceled'; seq: number }
  | { type: 'requestFailed'; seq: number; message: string }
  | { type: 'snapshot'; snapshot: BuildRunSnapshot }
  | { type: 'watchLost'; message: string }
  | { type: 'artifactChosen'; artifact: string }
  | { type: 'filesRequested' }
  | {
      type: 'filesRead'
      seq: number
      manifest: ArtifactTreeManifest
      verified: boolean
    }
  | { type: 'filesFailed'; seq: number; message: string }
  | { type: 'promoteRequested'; target: string }
  | { type: 'promoted'; seq: number; snapshot?: BuildRunSnapshot }
  | { type: 'promoteFailed'; seq: number; message: string }

/** initialBuildRun is the model before any run is known. */
export const initialBuildRun: BuildRunModel = {
  seq: 0,
  request: { kind: 'none' },
  artifact: '',
  files: { kind: 'none' },
  promotion: { kind: 'none' },
}

// terminalPhases end a run: its watch stops and nothing moves it again.
const terminalPhases = new Set([
  RunPhase.SUCCEEDED,
  RunPhase.FAILED,
  RunPhase.CANCELED,
  RunPhase.ACCESS_DENIED,
  RunPhase.WORKER_LOST,
  RunPhase.STALE,
])

/** runEnded reports whether a snapshot is in a terminal phase. */
export function runEnded(s: BuildRunSnapshot | undefined): boolean {
  return terminalPhases.has(s?.phase ?? RunPhase.UNKNOWN)
}

/** refOf names the run a snapshot describes. */
export function refOf(s: BuildRunSnapshot, operationKey?: string): RunRef {
  return {
    runId: s.runId ?? '',
    childSpaceId: s.childSpaceId ?? '',
    jobKey: s.jobKey ?? '',
    ...(operationKey ? { operationKey } : {}),
  }
}

// operationPhaseToRunPhase maps a persisted BuildOperation phase to RunPhase.
function operationPhaseToRunPhase(phase: OperationPhase | undefined): RunPhase {
  switch (phase ?? OperationPhase.UNKNOWN) {
    case OperationPhase.PLANNED:
      return RunPhase.PLANNED
    case OperationPhase.SUBMITTING:
    case OperationPhase.RUNNING:
      return RunPhase.RUNNING
    case OperationPhase.VERIFYING:
      return RunPhase.VERIFYING
    case OperationPhase.SUCCEEDED:
      return RunPhase.SUCCEEDED
    case OperationPhase.FAILED:
      return RunPhase.FAILED
    case OperationPhase.CANCELED:
      return RunPhase.CANCELED
    case OperationPhase.ACCESS_DENIED:
      return RunPhase.ACCESS_DENIED
    case OperationPhase.WORKER_LOST:
      return RunPhase.WORKER_LOST
    case OperationPhase.STALE:
      return RunPhase.STALE
    default:
      return RunPhase.UNKNOWN
  }
}

/**
 * snapshotFromOperation projects a persisted parent-World BuildOperation into
 * a minimal BuildRunSnapshot until WatchBuildRun delivers the full snapshot.
 */
export function snapshotFromOperation(op: BuildOperation): BuildRunSnapshot {
  return {
    runId: op.runId ?? '',
    jobKey: op.jobKey ?? '',
    childSpaceId: op.childSpaceId ?? '',
    workspaceKey: op.workspaceKey ?? '',
    workspaceRevision: op.workspaceRevision ?? 0n,
    mode: op.mode ?? BuildMode.UNKNOWN,
    planDigest: op.planDigest ?? '',
    inputDigest: op.inputDigest ?? '',
    phase: operationPhaseToRunPhase(op.phase),
    outputsVerified: op.outputsVerified ?? false,
    deviceKey: op.deviceKey ?? '',
    workerKey: op.workerKey ?? '',
    clusterKey: op.clusterKey ?? '',
    failureReason: op.failureReason ?? '',
    updatedAt: op.updatedAt,
  }
}

// show replaces the run shown with a new one and forgets the old run's files.
function show(
  m: BuildRunModel,
  s: BuildRunSnapshot,
  operationKey?: string,
): BuildRunModel {
  return {
    ...m,
    ref: refOf(s, operationKey),
    run: s,
    opPhase: undefined,
    watchLost: undefined,
    artifact: '',
    files: { kind: 'none' },
    promotion: { kind: 'none' },
  }
}

// phaseRank orders the phases the build service moves a run through:
// planned, running, verifying, then one terminal phase. The service never
// moves a run back, so a lower rank is an older snapshot.
function phaseRank(s: BuildRunSnapshot | undefined): number {
  if (runEnded(s)) return 4
  switch (s?.phase ?? RunPhase.UNKNOWN) {
    case RunPhase.PLANNED:
      return 1
    case RunPhase.RUNNING:
      return 2
    case RunPhase.VERIFYING:
      return 3
    default:
      return 0
  }
}

// accept takes a snapshot of the run shown. A snapshot of another run is
// dropped, and a run never moves back a phase: a start answer that arrives
// after the watch saw the run end, or a planned snapshot the watch sent
// before Start, cannot relabel the run or offer Start again.
function accept(m: BuildRunModel, s: BuildRunSnapshot): BuildRunModel {
  if (!s.runId || s.runId !== m.ref?.runId) return m
  const nextRank = phaseRank(s)
  const curRank = phaseRank(m.run)
  if (nextRank < curRank) return m
  // Do not overwrite a richer WatchBuildRun snapshot of the same phase with a
  // lighter BuildOperation projection that has no tasks, preview, or outcome.
  if (
    nextRank === curRank &&
    m.run &&
    ((m.run.tasks?.length ?? 0) > 0 ||
      !!m.run.preview ||
      !!m.run.outcome ||
      (m.run.promoteTargets?.length ?? 0) > 0) &&
    (s.tasks?.length ?? 0) === 0 &&
    !s.preview &&
    !s.outcome &&
    (s.promoteTargets?.length ?? 0) === 0
  ) {
    return m
  }
  const ref: RunRef = {
    runId: s.runId,
    childSpaceId: s.childSpaceId || m.ref.childSpaceId,
    jobKey: s.jobKey || m.ref.jobKey,
    ...(m.ref.operationKey ? { operationKey: m.ref.operationKey } : {}),
  }
  const opPhase = nextRank >= 2 ? undefined : m.opPhase
  return { ...m, ref, run: s, opPhase, watchLost: undefined }
}

// settled clears the request when an answer is for it.
function settled(m: BuildRunModel, seq: number): BuildRunModel | null {
  if (m.request.kind === 'none' || m.request.seq !== seq) return null
  return { ...m, request: { kind: 'none' } }
}

/** buildRunReducer applies one press, answer or snapshot to the model. */
export function buildRunReducer(
  m: BuildRunModel,
  e: BuildRunEvent,
): BuildRunModel {
  switch (e.type) {
    case 'hostChanged':
      // Runs live on the host that ran them: another host starts over, and
      // the sequence moves on so no answer from the old host applies.
      return { ...initialBuildRun, seq: m.seq + 1 }
    case 'restored':
      // A run or persisted operation the editor showed before is watched again.
      if (m.ref || (!e.ref.runId && !e.ref.operationKey)) return m
      return { ...m, ref: e.ref }
    case 'listed': {
      // With no run remembered, the newest run of this OS Config shows.
      const newest = e.runs.find((r) => !!r.runId)
      if (m.ref || !newest) return m
      return show(m, newest)
    }
    case 'operationUpdated': {
      const op = e.operation
      const phase = op.phase ?? OperationPhase.UNKNOWN
      const ref: RunRef = {
        runId: op.runId || m.ref?.runId || '',
        childSpaceId: op.childSpaceId || m.ref?.childSpaceId || '',
        jobKey: op.jobKey || m.ref?.jobKey || '',
        operationKey: e.operationKey || m.ref?.operationKey,
      }
      const opPhase =
        phase === OperationPhase.PLANNING || phase === OperationPhase.SUBMITTING
          ? phase
          : undefined
      let next: BuildRunModel = { ...m, ref, opPhase, watchLost: undefined }
      if (ref.runId && phase !== OperationPhase.PLANNING) {
        const projected = snapshotFromOperation(op)
        next =
          m.run?.runId === ref.runId
            ? accept(next, projected)
            : show(next, projected, ref.operationKey)
        next = { ...next, opPhase }
      } else if (
        phase === OperationPhase.FAILED ||
        phase === OperationPhase.ACCESS_DENIED ||
        phase === OperationPhase.CANCELED ||
        phase === OperationPhase.STALE
      ) {
        next = {
          ...next,
          problem: op.failureReason || m.problem,
        }
      }
      return next
    }
    case 'planRequested':
      if (m.request.kind !== 'none') return m
      return {
        ...m,
        seq: m.seq + 1,
        request: { kind: 'planning', seq: m.seq + 1, request: e.request },
        problem: undefined,
      }
    case 'planned': {
      // A plan is a new run; it shows from its planned snapshot.
      const next = settled(m, e.seq)
      if (!next || m.request.kind !== 'planning' || !e.snapshot.runId) return m
      return show(next, e.snapshot, m.ref?.operationKey)
    }
    case 'startRequested': {
      // Start sends the saved revision as its fence; a plan of another
      // revision is outdated and needs a new plan.
      const r = m.run
      if (m.request.kind !== 'none' || r?.phase !== RunPhase.PLANNED) return m
      if ((r.workspaceRevision ?? 0n) !== e.savedRevision) return m
      return {
        ...m,
        seq: m.seq + 1,
        request: {
          kind: 'starting',
          seq: m.seq + 1,
          runId: r.runId ?? '',
          planDigest: r.planDigest ?? '',
          expectedRevision: e.savedRevision,
        },
        problem: undefined,
      }
    }
    case 'started': {
      const next = settled(m, e.seq)
      if (!next) return m
      return e.snapshot ? accept(next, e.snapshot) : next
    }
    case 'cancelRequested': {
      const phase = m.run?.phase
      if (m.request.kind !== 'none' || !m.ref) return m
      if (phase !== RunPhase.RUNNING && phase !== RunPhase.VERIFYING) return m
      return {
        ...m,
        seq: m.seq + 1,
        request: { kind: 'canceling', seq: m.seq + 1, ref: m.ref },
        problem: undefined,
      }
    }
    case 'canceled':
      // The watch reports the canceled phase; the answer only ends the press.
      return settled(m, e.seq) ?? m
    case 'requestFailed': {
      const next = settled(m, e.seq)
      return next ? { ...next, problem: e.message } : m
    }
    case 'snapshot': {
      // Any snapshot of the run shown proves the watch is back, even one
      // older than the phase already shown.
      const next = accept(m, e.snapshot)
      if (e.snapshot.runId !== m.ref?.runId || !next.watchLost) return next
      return { ...next, watchLost: undefined }
    }
    case 'watchLost':
      return m.ref ? { ...m, watchLost: e.message } : m
    case 'artifactChosen':
      // A copy in flight keeps the tree it copies shown until it answers.
      if (m.promotion.kind === 'promoting' || e.artifact === m.artifact)
        return m
      return {
        ...m,
        artifact: e.artifact,
        files: { kind: 'none' },
        promotion: { kind: 'none' },
      }
    case 'filesRequested':
      if (m.files.kind === 'reading' || !runVerified(m.run)) return m
      return {
        ...m,
        seq: m.seq + 1,
        files: { kind: 'reading', seq: m.seq + 1, artifact: m.artifact },
      }
    case 'filesRead':
      if (m.files.kind !== 'reading' || m.files.seq !== e.seq) return m
      return {
        ...m,
        files: { kind: 'read', manifest: e.manifest, verified: e.verified },
      }
    case 'filesFailed':
      if (m.files.kind !== 'reading' || m.files.seq !== e.seq) return m
      return { ...m, files: { kind: 'failed', message: e.message } }
    case 'promoteRequested':
      if (m.promotion.kind === 'promoting' || m.promotion.kind === 'promoted')
        return m
      if (!m.ref || !runVerified(m.run)) return m
      return {
        ...m,
        seq: m.seq + 1,
        promotion: {
          kind: 'promoting',
          seq: m.seq + 1,
          target: e.target,
          ref: m.ref,
          artifact: m.artifact,
        },
      }
    case 'promoted': {
      const p = m.promotion
      if (p.kind !== 'promoting' || p.seq !== e.seq) return m
      const next: BuildRunModel = {
        ...m,
        promotion: { kind: 'promoted', target: p.target },
      }
      return e.snapshot ? accept(next, e.snapshot) : next
    }
    case 'promoteFailed':
      if (m.promotion.kind !== 'promoting' || m.promotion.seq !== e.seq)
        return m
      return { ...m, promotion: { kind: 'failed', message: e.message } }
  }
}

/** runVerified reports a run the service finished with verified outputs. */
function runVerified(s: BuildRunSnapshot | undefined): boolean {
  return s?.phase === RunPhase.SUCCEEDED && (s.outputsVerified ?? false)
}

/** BuildPhase is the build as the person sees it. */
export type BuildPhase =
  | 'none'
  | 'connecting'
  | 'unreachable'
  | 'planning'
  | 'planned'
  | 'outdated'
  | 'starting'
  | 'running'
  | 'verifying'
  | 'canceling'
  | 'succeeded'
  | 'failed'
  | 'canceled'
  | 'accessDenied'
  | 'workerLost'
  | 'stale'

/**
 * buildPhase derives what the person sees from the model and the saved
 * revision. A planned run of an older saved revision is outdated and must
 * be planned again; a succeeded run whose outputs are not verified yet is
 * still verifying.
 */
export function buildPhase(
  m: BuildRunModel,
  savedRevision: bigint,
): BuildPhase {
  const req = m.request.kind
  if (req === 'planning') return 'planning'
  if (req === 'starting') return 'starting'
  if (req === 'canceling') return 'canceling'
  if (m.opPhase === OperationPhase.PLANNING) return 'planning'
  if (m.opPhase === OperationPhase.SUBMITTING) return 'starting'
  const r = m.run
  // A remembered run connects until its watch answers; a watch that failed
  // first leaves the run unreachable, never Not built.
  if (!r) {
    if (!m.ref) return 'none'
    return m.watchLost ? 'unreachable' : 'connecting'
  }
  switch (r.phase ?? RunPhase.UNKNOWN) {
    case RunPhase.UNKNOWN:
      return 'connecting'
    case RunPhase.PLANNED:
      return (r.workspaceRevision ?? 0n) === savedRevision
        ? 'planned'
        : 'outdated'
    case RunPhase.RUNNING:
      return 'running'
    case RunPhase.VERIFYING:
      return 'verifying'
    case RunPhase.SUCCEEDED:
      return (r.outputsVerified ?? false) ? 'succeeded' : 'verifying'
    case RunPhase.FAILED:
      return 'failed'
    case RunPhase.CANCELED:
      return 'canceled'
    case RunPhase.ACCESS_DENIED:
      return 'accessDenied'
    case RunPhase.WORKER_LOST:
      return 'workerLost'
    case RunPhase.STALE:
      return 'stale'
  }
}

/** BuildPress is a press the Build view can offer. */
export type BuildPress = 'plan' | 'start' | 'cancel' | 'files' | 'promote'

/** BuildGate is what the editor knows about who builds what, and where. */
export interface BuildGate {
  // service is false when this Space has no OS build service.
  service: boolean
  writer: boolean
  // saved is a saved OS Config with no edits or save in flight.
  saved: boolean
  // deviceKey is the linked OS host's Device key, or empty: a build runs on
  // the host that plans it.
  deviceKey: string
}

// busyPhases hold Plan back: a request or a live run is in flight.
const busyPhases = new Set<BuildPhase>([
  'connecting',
  'planning',
  'starting',
  'running',
  'verifying',
  'canceling',
])

/**
 * buildPresses lists the presses that work now, as BuildRun.tla's Shown: a
 * press that cannot work is left out and planBlock says why.
 */
export function buildPresses(
  m: BuildRunModel,
  phase: BuildPhase,
  g: BuildGate,
): Set<BuildPress> {
  const out = new Set<BuildPress>()
  const live = g.service && g.writer
  if (live && g.saved && g.deviceKey && !busyPhases.has(phase)) out.add('plan')
  if (live && g.saved && phase === 'planned') out.add('start')
  // Cancel matches the reducer: the service cancels only a RUNNING or
  // VERIFYING run, not a SUCCEEDED one whose outputs are still verifying.
  const runPhase = m.run?.phase
  const cancelable =
    runPhase === RunPhase.RUNNING || runPhase === RunPhase.VERIFYING
  if (live && cancelable && (phase === 'running' || phase === 'verifying'))
    out.add('cancel')
  if (g.service && phase === 'succeeded' && m.files.kind !== 'reading')
    out.add('files')
  const p = m.promotion.kind
  if (live && phase === 'succeeded' && (p === 'none' || p === 'failed'))
    out.add('promote')
  return out
}

/** planBlock says why Plan is missing, or undefined when it shows or need not. */
export function planBlock(phase: BuildPhase, g: BuildGate): string | undefined {
  if (!g.deviceKey) return 'Builds run on the OS host. Connect one above.'
  if (!g.service)
    return 'Building needs the OS build service, which this host does not offer. Your saved OS Config is kept for it.'
  if (!g.writer)
    return 'You can watch builds of this OS Config but not start one.'
  if (busyPhases.has(phase)) return undefined
  if (!g.saved)
    return 'A build uses the saved OS Config. Save or discard the draft first.'
  return undefined
}

/** PlanChoice is what the person chose for a new plan. */
export interface PlanChoice {
  deviceKey: string
  mode: BuildMode
}

// handoffRolePrefix names a verified system source output of a Spacewave
// OS run, as os/build/service exposes it: role:<role>.
const handoffRolePrefix = 'role:'

// handoffRoles are the output roles os/sources assembles for a Spacewave OS
// build (os/sources OutputRole). A plan grants each one a copy target ahead
// of time, since the service freezes the grants when it plans the run.
const handoffRoles = [
  'base_root',
  'bootloader',
  'device_trees',
  'firmware',
  'initramfs_inputs',
  'kernel',
  'modules',
]

/**
 * promoteTarget is the Space object a verified output tree is copied to:
 * <workspaceKey>/images for the primary tree, <workspaceKey>/roles/<role>
 * for a role:<role> output, and none for any other tree, which no plan
 * grants a target.
 */
export function promoteTarget(
  workspaceKey: string,
  artifact = '',
): string | undefined {
  if (!artifact) return `${workspaceKey}/images`
  if (!artifact.startsWith(handoffRolePrefix)) return undefined
  const role = artifact.slice(handoffRolePrefix.length)
  return /^[a-z0-9_]+$/.test(role) ? `${workspaceKey}/roles/${role}` : undefined
}

/**
 * promoteGranted reports whether the run's plan granted target a copy. The
 * service freezes a run's grants when it plans the run and lists them on
 * every snapshot, so a run planned before a grant existed never gains it:
 * Copy stays off and a new plan is the fix. O(grants) per call.
 */
export function promoteGranted(
  run: BuildRunSnapshot | undefined,
  target: string | undefined,
): boolean {
  return !!target && (run?.promoteTargets ?? []).includes(target)
}

/** ungrantedText says why a verified tree offers no copy, and the fix. */
export function ungrantedText(noun: string): string {
  return `This run was planned without permission to copy the ${noun}. Plan the build again to copy it.`
}

/** RunArtifact is one output tree of a verified run a person can open. */
export interface RunArtifact {
  // artifact is what the model and the service name it: empty for the
  // primary tree.
  artifact: string
  // name is the tree's name in the run's artifact list.
  name: string
  label: string
  // noun names the tree in a sentence: "images", "base root".
  noun: string
}

/**
 * runArtifacts lists the output trees of a run a person can inspect and
 * copy: the primary tree first, named by the run's outcome, then each
 * role:<role> system source output. Per-package trees stay listed in the
 * run's outputs without presses. O(artifacts) per call.
 */
export function runArtifacts(run: BuildRunSnapshot | undefined): RunArtifact[] {
  const out = run?.outcome
  const primary =
    (out?.case === 'succeeded' ? out.value.primaryOutputTree : '') || 'images'
  const list: RunArtifact[] = [
    {
      artifact: '',
      name: primary,
      label: `Images (${primary})`,
      noun: 'images',
    },
  ]
  for (const t of run?.artifacts ?? []) {
    const name = t.name ?? ''
    if (!name.startsWith(handoffRolePrefix)) continue
    const role = name.slice(handoffRolePrefix.length)
    const label = roleLabel[role] ?? name
    list.push({ artifact: name, name, label, noun: label.toLowerCase() })
  }
  return list
}

/**
 * promoteFailure states why a copy failed. A run planned before its output
 * was granted a target can never copy it, so the fix is a new plan.
 */
export function promoteFailure(message: string): string {
  if (message.includes('promote grant missing'))
    return 'This run was planned without permission to copy this output. Plan the build again to copy it.'
  return message
}

// roleLabel names each system source output for a person.
const roleLabel: Record<string, string> = {
  base_root: 'Base root',
  bootloader: 'Bootloader',
  device_trees: 'Device trees',
  firmware: 'Firmware',
  initramfs_inputs: 'Initramfs inputs',
  kernel: 'Kernel',
  modules: 'Kernel modules',
}

/**
 * planRequest asks the service to plan a build of the saved revision. It
 * grants the images target, and for a Spacewave OS Config, whose run hands
 * off system source outputs, one target per output role.
 */
export function planRequest(
  workspaceKey: string,
  savedRevision: bigint,
  choice: PlanChoice,
  previousRunId: string | undefined,
  roleOutputs = false,
): PlanBuildRequest {
  const roles = roleOutputs ? handoffRoles : []
  return {
    workspaceKey,
    expectedWorkspaceRevision: savedRevision,
    mode: choice.mode,
    deviceKey: choice.deviceKey,
    previousRunId: previousRunId || undefined,
    promoteTargets: [
      `${workspaceKey}/images`,
      ...roles.map((r) => `${workspaceKey}/roles/${r}`),
    ],
  }
}

/** defaultMode plans per package, which previews what a build reuses. */
export const defaultMode = BuildMode.GRAPH

/** phaseLabel names each build phase for the state chip and the Build view. */
export const phaseLabel: Record<BuildPhase, string> = {
  none: 'Not built',
  connecting: 'Reading build',
  unreachable: 'Build unreachable',
  planning: 'Planning build',
  planned: 'Build planned',
  outdated: 'Plan outdated',
  starting: 'Starting build',
  running: 'Building',
  verifying: 'Verifying outputs',
  canceling: 'Canceling build',
  succeeded: 'Build succeeded',
  failed: 'Build failed',
  canceled: 'Build canceled',
  accessDenied: 'Build denied',
  workerLost: 'Worker lost',
  stale: 'Build stale',
}

/** durationText states an estimate, or Unknown without measured history. */
export function durationText(known: boolean | undefined, seconds?: bigint) {
  if (!(known ?? false)) return 'Unknown'
  const s = Number(seconds ?? 0n)
  if (s < 60) return `${s} s`
  const min = Math.round(s / 60)
  return min < 60 ? `${min} min` : `${Math.floor(min / 60)} h ${min % 60} min`
}

/** reasonLabel names why the plan rebuilds a package. */
export const reasonLabel: Record<InvalidationReason, string> = {
  [InvalidationReason.UNKNOWN]: 'Unknown reason',
  [InvalidationReason.GLOBAL_CONFIG_CHANGED]: 'Configuration changed',
  [InvalidationReason.BUILD_ENV_CHANGED]: 'Build environment changed',
  [InvalidationReason.PACKAGE_INPUT_CHANGED]: 'Package inputs changed',
  [InvalidationReason.PATCH_CHANGED]: 'Patches changed',
  [InvalidationReason.PREDECESSOR_CHANGED]: 'A dependency rebuilds',
  [InvalidationReason.NEW_PACKAGE]: 'New package',
  [InvalidationReason.NO_CACHE_ENTRY]: 'Not built before',
}

/** bytesText states a byte count in binary units. */
export function bytesText(n: bigint | undefined): string {
  const v = Number(n ?? 0n)
  if (v < 1024) return `${v} B`
  const units = ['KiB', 'MiB', 'GiB', 'TiB']
  let x = v / 1024
  let i = 0
  while (x >= 1024 && i < units.length - 1) {
    x /= 1024
    i++
  }
  return `${x.toFixed(1)} ${units[i]}`
}

/** taskState names a step's state without leaking raw TaskState_ enum prefixes. */
export function taskState(t: BuildTaskSnapshot): string {
  if (t.failed ?? false) return 'Failed'
  if (t.canceled ?? false) return 'Canceled'
  if (t.complete ?? false) return t.cachedFromTask ? 'Reused' : 'Done'
  const raw = (t.state ?? '').trim()
  if (!raw) return 'Waiting'
  const key = raw.replace(/^TaskState_/i, '').toUpperCase()
  switch (key) {
    case '':
    case 'UNSPECIFIED':
    case 'PENDING':
    case 'QUEUED':
    case 'WAITING':
      return 'Waiting'
    case 'RUNNING':
    case 'IN_PROGRESS':
      return 'Running'
    case 'COMPLETE':
    case 'COMPLETED':
    case 'SUCCEEDED':
      return t.cachedFromTask ? 'Reused' : 'Done'
    case 'FAILED':
      return 'Failed'
    case 'CANCELED':
    case 'CANCELLED':
      return 'Canceled'
    default:
      return key.charAt(0) + key.slice(1).toLowerCase().replace(/_/g, ' ')
  }
}

/** StepCounts tallies a run's steps by what a person needs to know. */
export interface StepCounts {
  total: number
  done: number
  reused: number
  running: number
  failed: number
}

/** stepCounts tallies steps; done counts reused steps too. */
export function stepCounts(tasks: BuildTaskSnapshot[]): StepCounts {
  const c = { total: tasks.length, done: 0, reused: 0, running: 0, failed: 0 }
  for (const t of tasks) {
    const s = taskState(t)
    if (s === 'Done' || s === 'Reused') c.done++
    if (s === 'Reused') c.reused++
    if (s === 'Running') c.running++
    if (s === 'Failed') c.failed++
  }
  return c
}

/** progressText words step counts in one line. */
export function progressText(c: StepCounts): string {
  const parts = [
    `${c.done} of ${c.total} steps done${c.reused ? ` (${c.reused} reused)` : ''}`,
  ]
  if (c.running) parts.push(`${c.running} running`)
  if (c.failed) parts.push(`${c.failed} failed`)
  return parts.join(', ')
}
