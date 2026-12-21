import {
  KconfigDomain,
  type DomainResolution,
  type KconfigEdit,
} from '@go/github.com/s4wave/spacewave/os/kconfig/kconfig.pb.js'
import type {
  LayerPlan,
  SaveDraftResponse,
  SolveResolved,
  SolveState,
  WorkspaceAuthoringState,
} from '@go/github.com/s4wave/spacewave/os/workspace/authoring.pb.js'
import { SkiffOSWorkspace } from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'

// The authoring model is the OS Editor's draft of one OS Config, kept
// against the saved revision the World holds and the Worker's answers.
// app/os/OSEditor.tla models the presses and events below; this reducer is
// their implementation and authoring-model.test.ts checks it against the
// spec's rules.
//
// The editor owns the draft and its revision. Every edit, reset or Setup
// change takes the next draft revision; the Worker's answer for any other
// revision is dropped, so a late answer never relabels a newer draft. Save
// is offered only for a resolved answer to the active revision whose
// roundtrip the Worker verified (SolveResolved.canSave).

// SavePhase is the save press: none in flight, saving the named draft
// revision, or refused with the draft kept for another try.
type SavePhase =
  | { kind: 'none' }
  | { kind: 'saving'; revision: bigint }
  | { kind: 'failed'; message: string }

// AuthoringModel is one OS Config's draft and its standing with the Worker.
export interface AuthoringModel {
  // committed is the saved OS Config; committedRevision its revision.
  committed: SkiffOSWorkspace
  committedRevision: bigint
  // baseRevision is the saved revision the draft was made against: the
  // fence ResolveDraft and SaveDraft send. A clean draft follows every save;
  // a changed draft keeps its base until the person discards it or keeps
  // their changes over the newer save, so a remote save never moves it.
  baseRevision: bigint
  // workspace holds the draft's Setup fields: board and layers.
  workspace: SkiffOSWorkspace
  // edits holds the draft's Kconfig edits, one per domain and symbol.
  edits: KconfigEdit[]
  // draftRevision is the active draft revision; it never decreases.
  draftRevision: bigint
  // dirty is set while the draft differs from the saved OS Config.
  dirty: boolean
  // solve is the Worker's answer for draftRevision, or the editor's own
  // running, stale or failed state for it. solve.draftRevision always
  // equals draftRevision.
  solve: SolveState
  // lastResolved is the latest resolved answer, shown dimmed while a newer
  // draft resolves or no Worker answers.
  lastResolved?: SolveResolved
  // layerPlan is the latest layer plan the Worker sent.
  layerPlan?: LayerPlan
  save: SavePhase
}

// AuthoringEvent is a press, a World change or a Worker event. Events that
// carry a revision apply only to that draft revision. The World owns the saved
// OS Config (saved); the Worker owns its session's layer plan and solve
// (state) and an import's draft (imported). The Worker's own draft workspace
// never becomes the saved one.
export type AuthoringEvent =
  | { type: 'saved'; workspace: SkiffOSWorkspace }
  | { type: 'state'; state: WorkspaceAuthoringState }
  | {
      type: 'imported'
      state: WorkspaceAuthoringState
      // replace takes the imported source and layers as the draft; otherwise
      // the import only reloaded the saved source for this session.
      replace: boolean
      // name names a new OS Config's draft; empty keeps the imported name.
      name?: string
    }
  | { type: 'editWorkspace'; workspace: SkiffOSWorkspace }
  | { type: 'editSymbol'; edit: KconfigEdit }
  | { type: 'discard' }
  | { type: 'keepMine' }
  | { type: 'resolveRequested' }
  | { type: 'solved'; state: SolveState }
  | { type: 'solveFailed'; revision: bigint; message: string }
  | { type: 'workerLost'; revision: bigint; reason: string }
  | { type: 'saveRequested' }
  | { type: 'saveSettled'; revision: bigint; response: SaveDraftResponse }
  | { type: 'saveFailed'; revision: bigint; message: string }

// idleSolve is the editor's state for a draft nobody asked to solve.
function idleSolve(revision: bigint): SolveState {
  return { draftRevision: revision, state: { case: 'idle', value: {} } }
}

// runningSolve marks a draft revision as waiting for the Worker.
function runningSolve(revision: bigint): SolveState {
  return {
    draftRevision: revision,
    state: { case: 'running', value: { stage: 'Waiting for a Worker' } },
  }
}

/** initialAuthoring is the model before the first snapshot arrives. */
export function initialAuthoring(workspace?: SkiffOSWorkspace): AuthoringModel {
  const ws = SkiffOSWorkspace.clone(workspace)
  return {
    committed: ws,
    committedRevision: ws.draftRevision ?? 0n,
    baseRevision: ws.draftRevision ?? 0n,
    workspace: ws,
    edits: [],
    draftRevision: 0n,
    dirty: false,
    solve: idleSolve(0n),
    save: { kind: 'none' },
  }
}

// sameTarget reports whether two edits name the same domain and symbol.
function sameTarget(a: KconfigEdit, b: KconfigEdit): boolean {
  return (
    (a.domain ?? KconfigDomain.UNKNOWN) ===
      (b.domain ?? KconfigDomain.UNKNOWN) &&
    (a.symbolName ?? '') === (b.symbolName ?? '')
  )
}

// isDirty compares the draft with the saved OS Config.
function isDirty(
  committed: SkiffOSWorkspace,
  workspace: SkiffOSWorkspace,
  edits: KconfigEdit[],
): boolean {
  return edits.length > 0 || !SkiffOSWorkspace.equals(committed, workspace)
}

// nextDraft takes the next draft revision for a changed draft and asks the
// Worker to solve it. A save in flight takes no edits.
function nextDraft(
  m: AuthoringModel,
  workspace: SkiffOSWorkspace,
  edits: KconfigEdit[],
): AuthoringModel {
  const revision = m.draftRevision + 1n
  return {
    ...m,
    workspace,
    edits,
    draftRevision: revision,
    dirty: isDirty(m.committed, workspace, edits),
    solve: runningSolve(revision),
    save: { kind: 'none' },
  }
}

// atLeast returns the greater of a draft revision and the Worker's.
function atLeast(revision: bigint, other: bigint | undefined): bigint {
  return other !== undefined && other > revision ? other : revision
}

// adopt accepts the Worker's answer for the active draft revision.
function adopt(m: AuthoringModel, state: SolveState): AuthoringModel {
  if ((state.draftRevision ?? 0n) !== m.draftRevision) return m
  const s = state.state
  if (!s?.case) return m
  return {
    ...m,
    solve: state,
    lastResolved: s.case === 'resolved' ? s.value : m.lastResolved,
    layerPlan:
      s.case === 'resolved' ? (s.value.layerPlan ?? m.layerPlan) : m.layerPlan,
  }
}

/** authoringReducer applies one press or Worker event to the model. */
export function authoringReducer(
  m: AuthoringModel,
  e: AuthoringEvent,
): AuthoringModel {
  switch (e.type) {
    case 'saved': {
      // A clean draft follows the saved OS Config and its revision. A
      // changed draft keeps its edits and its base, so it is behind the
      // newer save until the person discards or keeps their changes; a
      // draft the save made equal to the saved one follows it.
      const committed = SkiffOSWorkspace.clone(e.workspace)
      const committedRevision = committed.draftRevision ?? 0n
      const next = { ...m, committed, committedRevision }
      if (!m.dirty && m.save.kind !== 'saving')
        return {
          ...next,
          baseRevision: committedRevision,
          workspace: committed,
          edits: [],
          dirty: false,
        }
      const dirty = isDirty(committed, m.workspace, m.edits)
      if (!dirty && m.save.kind !== 'saving')
        return { ...next, baseRevision: committedRevision, dirty }
      return { ...next, dirty }
    }
    case 'state': {
      // A clean draft takes the Worker's active revision, so the next edit
      // outranks it; a changed draft keeps its own.
      let next: AuthoringModel = {
        ...m,
        layerPlan: e.state.layerPlan ?? m.layerPlan,
      }
      if (!m.dirty && m.save.kind !== 'saving') {
        const revision = atLeast(m.draftRevision, e.state.activeDraftRevision)
        if (revision !== m.draftRevision)
          next = {
            ...next,
            draftRevision: revision,
            solve: idleSolve(revision),
          }
      }
      return e.state.solveState ? adopt(next, e.state.solveState) : next
    }
    case 'imported': {
      // An import starts a new Worker session at the saved revision, so the
      // draft revision moves past it. A replacing import takes the imported
      // source as the draft; a changed draft is sent to the new session.
      if (m.save.kind === 'saving') return m
      const base = atLeast(m.draftRevision, e.state.activeDraftRevision)
      const next = { ...m, draftRevision: base, layerPlan: e.state.layerPlan }
      if (e.replace) {
        const ws = SkiffOSWorkspace.clone(e.state.workspace)
        if (e.name) ws.name = e.name
        return nextDraft(next, ws, m.edits)
      }
      if (m.dirty) return nextDraft(next, m.workspace, m.edits)
      return base === m.draftRevision
        ? next
        : { ...next, solve: idleSolve(base) }
    }
    case 'editWorkspace':
      if (m.save.kind === 'saving') return m
      return nextDraft(m, SkiffOSWorkspace.clone(e.workspace), m.edits)
    case 'editSymbol': {
      if (m.save.kind === 'saving') return m
      const edits = m.edits.filter((x) => !sameTarget(x, e.edit))
      edits.push(e.edit)
      return nextDraft(m, m.workspace, edits)
    }
    case 'discard':
      if (m.save.kind === 'saving' || !m.dirty) return m
      return nextDraft(
        { ...m, baseRevision: m.committedRevision },
        m.committed,
        [],
      )
    case 'keepMine':
      // The person keeps their changes over the newer save: the fence moves
      // to it and the draft resolves again against it before Save returns.
      if (m.save.kind === 'saving' || !isBehind(m)) return m
      return nextDraft(
        { ...m, baseRevision: m.committedRevision },
        m.workspace,
        m.edits,
      )
    case 'resolveRequested': {
      const c = m.solve.state?.case
      if (c !== 'failed' && c !== 'stale' && c !== 'idle') return m
      return { ...m, solve: runningSolve(m.draftRevision) }
    }
    case 'solved':
      return adopt(m, e.state)
    case 'solveFailed':
      if (e.revision !== m.draftRevision) return m
      return {
        ...m,
        solve: {
          draftRevision: m.draftRevision,
          state: { case: 'failed', value: { message: e.message } },
        },
      }
    case 'workerLost':
      if (e.revision !== m.draftRevision) return m
      return {
        ...m,
        solve: {
          draftRevision: m.draftRevision,
          state: {
            case: 'stale',
            value: { reason: e.reason, lastResolved: m.lastResolved },
          },
        },
      }
    case 'saveRequested':
      if (!canSave(m)) return m
      return { ...m, save: { kind: 'saving', revision: m.draftRevision } }
    case 'saveSettled': {
      if (m.save.kind !== 'saving' || m.save.revision !== e.revision) return m
      const state = e.response.state
      if (e.response.saved ?? false) {
        const committed = SkiffOSWorkspace.clone(
          state?.workspace ?? m.workspace,
        )
        const revision =
          state?.committedRevision ?? committed.draftRevision ?? 0n
        return {
          ...m,
          committed,
          committedRevision: revision,
          baseRevision: revision,
          workspace: committed,
          edits: [],
          dirty: false,
          save: { kind: 'none' },
        }
      }
      const solve = state?.solveState
      if (solve?.state?.case === 'conflict') {
        return {
          ...m,
          solve: { draftRevision: m.draftRevision, state: solve.state },
          save: { kind: 'none' },
        }
      }
      return {
        ...m,
        save: { kind: 'failed', message: 'The Worker refused the save.' },
      }
    }
    case 'saveFailed':
      if (m.save.kind !== 'saving' || m.save.revision !== e.revision) return m
      return { ...m, save: { kind: 'failed', message: e.message } }
  }
}

/** isBehind reports whether someone saved over the changed draft's base. */
export function isBehind(m: AuthoringModel): boolean {
  return m.dirty && m.baseRevision !== m.committedRevision
}

/**
 * canSave reports whether Save works: a changed draft, not behind a newer
 * save, whose active answer resolved and verified.
 */
export function canSave(m: AuthoringModel): boolean {
  if (!m.dirty || m.save.kind === 'saving' || isBehind(m)) return false
  const s = m.solve.state
  return (
    m.solve.draftRevision === m.draftRevision &&
    s?.case === 'resolved' &&
    (s.value.canSave ?? false)
  )
}

/** canBuild reports whether Build works: a saved OS Config, unchanged, with no save in flight. */
export function canBuild(m: AuthoringModel): boolean {
  return m.committedRevision > 0n && !m.dirty && m.save.kind !== 'saving'
}

/** canEdit reports whether the draft takes edits. */
export function canEdit(m: AuthoringModel): boolean {
  return m.save.kind !== 'saving'
}

/** domainEdits lists the draft's edits in one domain. */
export function domainEdits(
  m: AuthoringModel,
  domain: KconfigDomain,
): KconfigEdit[] {
  return m.edits.filter((x) => (x.domain ?? KconfigDomain.UNKNOWN) === domain)
}

/**
 * domainResolution returns the answer to show for one domain and whether it
 * belongs to an older draft: the active answer when it resolved, otherwise
 * the latest resolved one, marked stale.
 */
export function domainResolution(
  m: AuthoringModel,
  domain: KconfigDomain,
): { resolution?: DomainResolution; stale: boolean } {
  const pick = (r?: SolveResolved) =>
    domain === KconfigDomain.LINUX ? r?.linux : r?.buildroot
  const s = m.solve.state
  if (s?.case === 'resolved') return { resolution: pick(s.value), stale: false }
  return { resolution: pick(m.lastResolved), stale: !!m.lastResolved }
}

// stageWords words the native solver's stage slugs.
const stageWords: Record<string, string> = {
  'resolving-kconfig': 'reading the Kconfig options',
  'buildroot-defconfig': 'expanding the Buildroot defconfig',
}

/**
 * solveStageText words a running solve's stage for a person: a known slug
 * from the Worker in words, any other slug with its dashes as spaces, and
 * the editor's own sentence as it is.
 */
export function solveStageText(stage: string): string {
  const s = stage.trim()
  if (stageWords[s]) return stageWords[s]
  if (/^[a-z0-9]+([-_][a-z0-9]+)+$/.test(s)) return s.replace(/[-_]/g, ' ')
  return s
}

/**
 * layerPlanStale is whether the layer plan shown is for an earlier draft:
 * an edit starts a new solve, so the plan lags while that solve runs, has
 * no Worker, fails or conflicts. An idle solve is a clean draft whose plan
 * the Worker sent with its session, and a resolved one carries its plan.
 */
export function layerPlanStale(m: AuthoringModel): boolean {
  if (!m.layerPlan) return false
  const c = m.solve.state?.case
  return c === 'running' || c === 'stale' || c === 'failed' || c === 'conflict'
}
