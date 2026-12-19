import type { BadgeVariant } from '@s4wave/web/ui/badge-variants.js'

import { isBehind, type AuthoringModel } from './authoring-model.js'
import { phaseLabel, type BuildPhase } from './build-run.js'
import { isLinuxPreview } from './kconfig/kconfig-symbols.js'

// The OS Editor's state chip, derived in the order OSEditor.tla's Hint
// names the spec's states: the shown catalog's load, then a save, a newer
// save over the draft's base, the solve of an edited draft and its Worker,
// then the build of the saved one. The bar's description says when access
// is pending or read only.

/** CatalogPhase is the load of the catalog the current view shows. */
export type CatalogPhase = 'loading' | 'failed' | 'loaded'

/** EditorChip is the short state the bar shows beside the title. */
export interface EditorChip {
  label: string
  variant: BadgeVariant
}

/**
 * editorChip names what the person sees: the catalog loading or failed, a
 * save, a newer save over the draft, the draft's solve, a Worker gone, then
 * the latest build of the saved OS Config.
 * A build reads Build succeeded only once the build service verified its outputs.
 */
export function editorChip(
  m: AuthoringModel,
  catalog: CatalogPhase,
  build: BuildPhase,
  online: boolean,
): EditorChip {
  if (catalog === 'loading')
    return { label: 'Loading catalog', variant: 'muted' }
  if (catalog === 'failed')
    return { label: 'Catalog failed', variant: 'conflict' }
  if (m.save.kind === 'saving') return { label: 'Saving', variant: 'muted' }
  if (isBehind(m)) return { label: 'Saved elsewhere', variant: 'conflict' }

  // The solve of the current draft.
  switch (m.solve.state?.case) {
    case 'running':
      return { label: 'Resolving', variant: 'muted' }
    case 'conflict':
      return { label: 'Conflict', variant: 'conflict' }
    case 'stale':
      return { label: 'No Worker online', variant: 'outline' }
    case 'failed':
      return { label: 'Resolve failed', variant: 'conflict' }
  }

  // An edited draft waits for Save.
  if (m.dirty) {
    if (m.save.kind === 'failed')
      return { label: 'Save failed', variant: 'conflict' }
    if (!online) return { label: 'Offline', variant: 'outline' }
    const s = m.solve.state
    if (s?.case === 'resolved') {
      if (!(s.value.canSave ?? false))
        return { label: 'Not verified', variant: 'outline' }
      // A Linux preview is saveable but not the final board configuration.
      return isLinuxPreview(s.value.linux?.sourcePin)
        ? { label: 'Resolved as preview', variant: 'outline' }
        : { label: 'Resolved', variant: 'brand' }
    }
    return { label: 'Edited', variant: 'muted' }
  }

  // The saved OS Config and its latest build.
  if (build === 'none') return { label: 'Saved', variant: 'muted' }
  return { label: phaseLabel[build], variant: phaseVariant[build] }
}

// phaseVariant colors each build phase's chip.
const phaseVariant: Record<BuildPhase, BadgeVariant> = {
  none: 'muted',
  connecting: 'muted',
  unreachable: 'outline',
  planning: 'muted',
  planned: 'outline',
  outdated: 'outline',
  starting: 'muted',
  running: 'muted',
  verifying: 'muted',
  canceling: 'muted',
  succeeded: 'success',
  failed: 'conflict',
  canceled: 'outline',
  accessDenied: 'conflict',
  workerLost: 'conflict',
  stale: 'outline',
}
