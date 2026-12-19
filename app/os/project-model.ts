import type {
  ImportProjectRequest,
  LayerPlan,
  ResolvedLayer,
} from '@go/github.com/s4wave/spacewave/os/workspace/authoring.pb.js'
import type { SkiffOSLayer } from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'

import type { SourceProblem } from './source-ref.js'

// The project model is an OS Config's source as the editor sees it: the
// import that loads the source's layers, and a proposed board and layer list
// previewed before it becomes a draft edit. The Worker owns both answers; the
// model owns their sequence. Each import and each proposal takes the next
// seq, and an answer for any other seq is dropped, so a slow preview never
// relabels a newer proposal.

/**
 * ImportJob is one import of a project's source. replace makes the imported
 * source and layers the draft; otherwise the import only reloads the saved
 * source into the Worker's session. name names a new OS Config's draft.
 */
export interface ImportJob {
  request: ImportProjectRequest
  replace: boolean
  name?: string
}

/** ImportPhase is the latest import of the project's source. */
export type ImportPhase =
  | { kind: 'idle' }
  | { kind: 'importing'; seq: number; job: ImportJob }
  | { kind: 'ready'; seq: number; job: ImportJob; available: ResolvedLayer[] }
  | { kind: 'failed'; seq: number; job: ImportJob; problem: SourceProblem }

/** PreviewPhase is the Worker's answer to one proposal. */
type PreviewPhase =
  | { kind: 'pending' }
  | { kind: 'ready'; plan: LayerPlan }
  | { kind: 'failed'; problem: SourceProblem }

/** Proposal is a board and ordered layers not yet in the draft. */
export interface Proposal {
  seq: number
  board: string
  layers: SkiffOSLayer[]
  preview: PreviewPhase
}

/** ProjectModel is the source import and the pending layer proposal. */
export interface ProjectModel {
  seq: number
  importing: ImportPhase
  proposal?: Proposal
}

/** ProjectEvent is a press or a Worker answer. */
export type ProjectEvent =
  | { type: 'importStarted'; job: ImportJob }
  | { type: 'imported'; seq: number; available: ResolvedLayer[] }
  | { type: 'importFailed'; seq: number; problem: SourceProblem }
  | { type: 'proposed'; board: string; layers: SkiffOSLayer[] }
  | { type: 'previewed'; seq: number; plan: LayerPlan }
  | { type: 'previewFailed'; seq: number; problem: SourceProblem }
  | { type: 'proposalClosed' }

/** initialProject is the model before any import. */
export const initialProject: ProjectModel = {
  seq: 0,
  importing: { kind: 'idle' },
}

/** projectReducer applies one press or Worker answer. */
export function projectReducer(m: ProjectModel, e: ProjectEvent): ProjectModel {
  switch (e.type) {
    case 'importStarted': {
      const seq = m.seq + 1
      return { seq, importing: { kind: 'importing', seq, job: e.job } }
    }
    case 'imported':
      if (m.importing.kind !== 'importing' || m.importing.seq !== e.seq)
        return m
      return {
        ...m,
        importing: {
          kind: 'ready',
          seq: e.seq,
          job: m.importing.job,
          available: e.available,
        },
      }
    case 'importFailed':
      if (m.importing.kind !== 'importing' || m.importing.seq !== e.seq)
        return m
      return {
        ...m,
        importing: {
          kind: 'failed',
          seq: e.seq,
          job: m.importing.job,
          problem: e.problem,
        },
      }
    case 'proposed': {
      const seq = m.seq + 1
      return {
        ...m,
        seq,
        proposal: {
          seq,
          board: e.board,
          layers: e.layers,
          preview: { kind: 'pending' },
        },
      }
    }
    case 'previewed':
      if (m.proposal?.seq !== e.seq) return m
      return {
        ...m,
        proposal: { ...m.proposal, preview: { kind: 'ready', plan: e.plan } },
      }
    case 'previewFailed':
      if (m.proposal?.seq !== e.seq) return m
      return {
        ...m,
        proposal: {
          ...m.proposal,
          preview: { kind: 'failed', problem: e.problem },
        },
      }
    case 'proposalClosed':
      return m.proposal ? { ...m, proposal: undefined } : m
  }
}

/** duplicateLayers names each layer chosen more than once. */
export function duplicateLayers(layers: SkiffOSLayer[]): string[] {
  const seen = new Set<string>()
  const dup = new Set<string>()
  for (const l of layers) {
    const name = l.name ?? ''
    if (seen.has(name)) dup.add(name)
    seen.add(name)
  }
  return [...dup]
}

/** LayerImpact is how a proposal changes the effective merge order. */
export interface LayerImpact {
  added: string[]
  dropped: string[]
  moved: string[]
}

// effectiveNames lists a plan's layers in merge order.
function effectiveNames(plan?: LayerPlan): string[] {
  return [...(plan?.effectiveLayers ?? [])]
    .sort((a, b) => (a.effectiveOrder ?? 0) - (b.effectiveOrder ?? 0))
    .map((l) => l.name ?? '')
}

/**
 * layerImpact compares the current merge order with a proposed one: layers
 * the proposal adds, including dependencies, layers it drops, including
 * dependencies nothing needs any more, and kept layers whose relative order
 * changed.
 */
export function layerImpact(
  current: LayerPlan | undefined,
  proposed: LayerPlan,
): LayerImpact {
  const before = effectiveNames(current)
  const after = effectiveNames(proposed)
  const a = new Set(after)
  const b = new Set(before)
  const keptBefore = before.filter((n) => a.has(n))
  const keptAfter = after.filter((n) => b.has(n))
  return {
    added: after.filter((n) => !b.has(n)),
    dropped: before.filter((n) => !a.has(n)),
    moved: keptAfter.filter((n, i) => keptBefore[i] !== n),
  }
}

/**
 * applyBlock says why a proposal cannot become a draft edit, or returns
 * undefined when it can: a layer chosen twice, a preview still running or
 * refused, or a plan the Worker blocked for a cycle or a missing layer.
 */
export function applyBlock(p: Proposal): string | undefined {
  const dup = duplicateLayers(p.layers)
  if (dup.length) return `${dup.join(', ')} is chosen more than once.`
  switch (p.preview.kind) {
    case 'pending':
      return 'Checking the layers with the Worker.'
    case 'failed':
      return p.preview.problem.text
    case 'ready':
      return (p.preview.plan.blocked ?? false)
        ? 'These layers cannot be merged. Fix the problems listed.'
        : undefined
  }
}
