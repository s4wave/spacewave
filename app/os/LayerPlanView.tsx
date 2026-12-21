import { LuCircleAlert } from 'react-icons/lu'

import {
  LayerRole,
  type LayerPlan,
  type ResolvedLayer,
} from '@go/github.com/s4wave/spacewave/os/workspace/authoring.pb.js'

import { KconfigDiagnostics } from './kconfig/KconfigDiagnostics.js'

/** LayerPlanViewProps shows a resolved layer plan. */
export interface LayerPlanViewProps {
  // plan is the Worker's latest plan, if one arrived.
  plan?: LayerPlan
  // stale marks a plan for an older draft than the one shown.
  stale: boolean
  // editable points to the chosen layers, whose order a person changes.
  editable?: boolean
}

/** roleLabel names the merge stage a layer applies in. */
function roleLabel(role: LayerRole | undefined): string {
  switch (role) {
    case LayerRole.BASE_PRE:
      return 'Base, first'
    case LayerRole.DEPENDENCY:
      return 'Added as a dependency'
    case LayerRole.REQUESTED:
      return 'Chosen'
    case LayerRole.REPO_OVERRIDE:
      return 'Repository override'
    case LayerRole.WORKSPACE_OVERRIDE:
      return 'Workspace override'
    case LayerRole.BASE_POST:
      return 'Base, last'
    default:
      return 'Unknown stage'
  }
}

// neededBy names the layers that pulled a layer in, or is empty.
function neededBy(l: ResolvedLayer): string {
  const by = l.requiredBy ?? []
  return by.length ? `Needed by ${by.join(', ')}` : ''
}

/**
 * LayerPlanView lists the layers a build merges, in the order the Worker
 * resolved, each with the stage it applies in, so a layer added as a
 * dependency of a chosen one reads as such. A blocked plan says the draft
 * cannot resolve until its diagnostics, such as a cycle or a missing layer,
 * are fixed.
 */
export function LayerPlanView({ plan, stale, editable }: LayerPlanViewProps) {
  if (!plan) {
    return (
      <p className="text-foreground-alt/60 text-xs">
        The merge order appears when a Worker resolves the layers.
      </p>
    )
  }

  const layers = [...(plan.effectiveLayers ?? [])].sort(
    (a, b) => (a.effectiveOrder ?? 0) - (b.effectiveOrder ?? 0),
  )
  const blocked = plan.blocked ?? false

  return (
    <section aria-label="Merge order" className="flex flex-col gap-2 text-xs">
      <h3 className="text-foreground-alt font-medium">
        Merge order{stale && ', from an earlier draft'}
      </h3>
      <p className="text-foreground-alt/60">
        The Worker adds each layer&apos;s dependencies and orders them.
        {editable &&
          ' To change the order, move layers in Chosen layers above.'}
      </p>
      {blocked && (
        <p role="alert" className="text-destructive flex items-center gap-1.5">
          <LuCircleAlert aria-hidden className="size-3.5 shrink-0" />
          These layers cannot be merged. Fix the problems below to resolve the
          draft.
        </p>
      )}
      {layers.length > 0 && (
        <ol
          aria-label="Layers in merge order"
          className={stale ? 'opacity-60' : undefined}
        >
          {layers.map((l, i) => (
            <li
              key={l.name}
              className="border-foreground/6 min-h-viewer-row grid-cols-layer-row grid items-baseline gap-2 border-b py-1 last:border-b-0"
            >
              <span className="text-foreground-alt/70 tabular-nums">
                {i + 1}
              </span>
              <span className="flex min-w-0 flex-col">
                <span
                  className="truncate font-mono"
                  title={l.description || l.name}
                >
                  {l.name}
                </span>
                {neededBy(l) && (
                  <span className="text-foreground-alt/60 truncate">
                    {neededBy(l)}
                  </span>
                )}
              </span>
              <span className="text-foreground-alt/60">
                {roleLabel(l.role)}
              </span>
            </li>
          ))}
        </ol>
      )}
      <KconfigDiagnostics
        diagnostics={plan.diagnostics ?? []}
        label="Layer problems"
      />
    </section>
  )
}
