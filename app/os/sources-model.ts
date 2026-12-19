import type {
  ApplyProviderSelectionResponse,
  PreviewProviderChangeResponse,
} from '@go/github.com/s4wave/spacewave/os/sources/service/service.pb.js'
import { SourceSlot } from '@go/github.com/s4wave/spacewave/os/sources/service/service.pb.js'
import {
  SystemSourceProviderKind as Kind,
  type ProviderSourceSelection,
} from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'

import { sourceProblem, type SourceProblem } from './source-ref.js'

// The provider change model is one change of the base root or kernel
// provider of a Spacewave OS Config, from a proposal to its save. The
// sources service owns the saved selection and every answer; this model
// owns their sequence and the saved revision each change is fenced on.
// Each proposal takes the next seq, and an answer for any other seq is
// dropped. A proposal is previewed first; Apply sends the preview's saved
// revision as the fence, and only for a preview with no blocking error.
// Once the World saves a newer revision the preview is stale and Apply
// stays off until it is previewed again, fenced on the newest saved
// revision. ProviderChange.tla specifies it.

/** ProviderChangeStep is where one provider change stands. */
type ProviderChangeStep =
  | { kind: 'previewing' }
  | { kind: 'previewed'; preview: PreviewProviderChangeResponse }
  | { kind: 'previewFailed'; problem: SourceProblem }
  | { kind: 'applying'; preview: PreviewProviderChangeResponse }
  | {
      kind: 'applyFailed'
      preview: PreviewProviderChangeResponse
      problem: SourceProblem
    }
  // stale: the saved OS Config moved past the revision this change was
  // previewed for, by another writer or a refused fence.
  | { kind: 'stale' }

/** ProviderChange is one proposed provider for one slot. */
export interface ProviderChange {
  seq: number
  slot: SourceSlot
  candidate: ProviderSourceSelection
  // restore asks the service to restore the slot's preserved draft.
  restore: boolean
  // revision is the saved revision the change is previewed and fenced on.
  revision: bigint
  step: ProviderChangeStep
}

/** SourcesModel is the open provider change and the last saved one. */
export interface SourcesModel {
  seq: number
  // seen is the latest saved revision the World reported.
  seen: bigint
  change?: ProviderChange
  // applied is the service's answer to the last change saved.
  applied?: ApplyProviderSelectionResponse
}

/** SourcesEvent is a press, a service answer or a World change. */
export type SourcesEvent =
  | {
      type: 'proposed'
      slot: SourceSlot
      candidate: ProviderSourceSelection
      restore: boolean
      revision: bigint
    }
  | { type: 'previewed'; seq: number; preview: PreviewProviderChangeResponse }
  | { type: 'previewFailed'; seq: number; problem: SourceProblem }
  | { type: 'applyRequested'; seq: number }
  | { type: 'applied'; seq: number; response: ApplyProviderSelectionResponse }
  | { type: 'applyFailed'; seq: number; problem: SourceProblem }
  | { type: 'saved'; revision: bigint }
  | { type: 'repreview' }
  | { type: 'closed' }

/** initialSources is the model with no provider change open. */
export const initialSources: SourcesModel = { seq: 0, seen: 0n }

/** sourcesReducer applies one press, service answer or World change. */
export function sourcesReducer(m: SourcesModel, e: SourcesEvent): SourcesModel {
  const c = m.change
  switch (e.type) {
    case 'proposed': {
      const seq = m.seq + 1
      return {
        seq,
        seen: m.seen,
        change: {
          seq,
          slot: e.slot,
          candidate: e.candidate,
          restore: e.restore,
          revision: e.revision,
          step: { kind: 'previewing' },
        },
      }
    }
    case 'repreview': {
      if (!c) return m
      const seq = m.seq + 1
      return {
        ...m,
        seq,
        change: {
          ...c,
          seq,
          revision: m.seen > c.revision ? m.seen : c.revision,
          step: { kind: 'previewing' },
        },
      }
    }
    case 'previewed':
      if (c?.seq !== e.seq || c.step.kind !== 'previewing') return m
      return {
        ...m,
        change: { ...c, step: { kind: 'previewed', preview: e.preview } },
      }
    case 'previewFailed':
      if (c?.seq !== e.seq || c.step.kind !== 'previewing') return m
      return {
        ...m,
        change: { ...c, step: { kind: 'previewFailed', problem: e.problem } },
      }
    case 'applyRequested':
      if (c?.seq !== e.seq || !canApply(c)) return m
      return {
        ...m,
        change: { ...c, step: { kind: 'applying', preview: previewOf(c) } },
      }
    case 'applied':
      if (c?.seq !== e.seq || c.step.kind !== 'applying') return m
      return { seq: m.seq, seen: m.seen, applied: e.response }
    case 'applyFailed':
      if (c?.seq !== e.seq || c.step.kind !== 'applying') return m
      // A refused fence, or any refusal once a newer save is known, leaves
      // the change stale: Apply would send an outdated fence.
      if (e.problem.kind === 'stale' || m.seen > c.revision)
        return {
          ...m,
          change: {
            ...c,
            revision: m.seen > c.revision ? m.seen : c.revision,
            step: { kind: 'stale' },
          },
        }
      return {
        ...m,
        change: {
          ...c,
          step: {
            kind: 'applyFailed',
            preview: c.step.preview,
            problem: e.problem,
          },
        },
      }
    case 'saved':
      // A save in flight settles by its own answer; any other change
      // previewed for an older revision must be previewed again.
      if (e.revision <= m.seen) return m
      if (!c || e.revision <= c.revision || c.step.kind === 'applying')
        return { ...m, seen: e.revision }
      if (c.step.kind === 'previewing')
        return {
          seq: m.seq + 1,
          seen: e.revision,
          change: { ...c, seq: m.seq + 1, revision: e.revision },
        }
      return {
        ...m,
        seen: e.revision,
        change: { ...c, revision: e.revision, step: { kind: 'stale' } },
      }
    case 'closed':
      return { seq: m.seq, seen: m.seen }
  }
}

// previewOf is the preview a previewed or refused change holds.
function previewOf(c: ProviderChange): PreviewProviderChangeResponse {
  const s = c.step
  return s.kind === 'previewed' ||
    s.kind === 'applying' ||
    s.kind === 'applyFailed'
    ? s.preview
    : {}
}

/** blockingErrors lists why a previewed change cannot be saved. */
export function blockingErrors(c: ProviderChange): string[] {
  const s = c.step
  if (s.kind !== 'previewed' && s.kind !== 'applyFailed') return []
  return s.preview.blockingErrors ?? []
}

/**
 * canApply reports whether Apply works: the change was previewed, or its
 * save failed for a reason other than the fence, and nothing blocks it.
 */
export function canApply(c: ProviderChange): boolean {
  const s = c.step
  return (
    (s.kind === 'previewed' || s.kind === 'applyFailed') &&
    blockingErrors(c).length === 0
  )
}

/**
 * providerProblem explains a refused preview or save of a provider. RPC
 * errors cross the wire as text, so the hook reads the saved revision back
 * after a refusal to decide staleness by number; these sentinels decide it
 * only when that read fails too: the service's ErrWorkspaceStale and the
 * World save's os_workspace.ErrRevisionConflict.
 */
export function providerProblem(err: unknown): SourceProblem {
  const message = err instanceof Error ? err.message : String(err)
  if (
    message.includes('workspace revision is stale') ||
    message.includes('workspace: revision conflict')
  )
    return {
      kind: 'stale',
      text: 'The OS Config was saved again since this preview. Preview again.',
    }
  if (message.includes('unimplemented'))
    return {
      kind: 'unavailable',
      text: 'The Worker for this Space does not offer provider choices yet.',
    }
  if (message.includes('write authority is required'))
    return {
      kind: 'readOnly',
      text: 'You can read this Space but not change it, so you cannot change a provider.',
    }
  return sourceProblem(err)
}

/** providerLabel names a system source provider. */
export function providerLabel(kind: Kind | undefined): string {
  switch (kind) {
    case Kind.SKIFFOS:
      return 'SkiffOS'
    case Kind.BUILDROOT:
      return 'Buildroot'
    case Kind.DEBIAN:
      return 'Debian'
    case Kind.GENTOO:
      return 'Gentoo'
    case Kind.ARCH:
      return 'Arch Linux'
    default:
      return 'None'
  }
}

/** rootOnly reports whether a provider supplies only a root tree, with no board support. */
export function rootOnly(kind: Kind | undefined): boolean {
  return kind === Kind.DEBIAN || kind === Kind.GENTOO || kind === Kind.ARCH
}

/** providerKinds lists every provider a base root or kernel slot offers. */
export const providerKinds: Kind[] = [
  Kind.SKIFFOS,
  Kind.BUILDROOT,
  Kind.DEBIAN,
  Kind.GENTOO,
  Kind.ARCH,
]

/** slotLabel names a provider slot. */
export function slotLabel(slot: SourceSlot): string {
  return slot === SourceSlot.KERNEL ? 'Kernel and modules' : 'Base root'
}

/** slotName is the preserved draft slot name of a provider slot. */
export function slotName(slot: SourceSlot): string {
  return slot === SourceSlot.KERNEL ? 'kernel' : 'base_root'
}
