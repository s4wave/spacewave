import { LuCircleAlert, LuCircleCheck } from 'react-icons/lu'

import type {
  DomainResolution,
  KconfigDomain,
  SymbolEntry,
} from '@go/github.com/s4wave/spacewave/os/kconfig/kconfig.pb.js'
import { cn } from '@s4wave/web/style/utils.js'
import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'

import {
  domainLabel,
  isLinuxPreview,
  pinLabel,
  setByLabel,
} from './kconfig-symbols.js'
import { KconfigDiagnostics } from './KconfigDiagnostics.js'

/** KconfigResolutionProps shows one domain's resolution. */
export interface KconfigResolutionProps {
  domain: KconfigDomain
  // resolution is the Worker's latest answer for this domain, if any.
  resolution?: DomainResolution
  // stale marks a resolution of an older draft revision than the one shown.
  stale: boolean
  // resolving is true while a Worker resolves the current draft.
  resolving: boolean
  // onSelect opens an option in the editor.
  onSelect: (symbolName: string) => void
}

/**
 * KconfigResolution shows what a Worker resolved for one domain: each option
 * the draft changes, its value and the place that set it, the minimal
 * fragment Save writes and where, whether that fragment reproduces the
 * resolved configuration, the digests, and the Worker's diagnostics. It shows
 * only what the Worker sent: with no resolution it says why, and an answer for
 * an older draft is dimmed and marked as earlier.
 */
export function KconfigResolution({
  domain,
  resolution,
  stale,
  resolving,
  onSelect,
}: KconfigResolutionProps) {
  const label = domainLabel(domain)

  // With no answer yet, say whether one is coming.
  if (!resolution) {
    return (
      <section
        aria-label={`${label} resolution`}
        className="text-foreground-alt/60 text-xs"
      >
        {resolving
          ? `A Worker is resolving the ${label} configuration.`
          : `No ${label} resolution yet. Change an option and a Worker resolves it.`}
      </section>
    )
  }

  const preview = isLinuxPreview(resolution.sourcePin)
  return (
    <section
      aria-label={`${label} resolution`}
      className={cn(
        'flex min-w-0 flex-col gap-3 text-xs',
        stale && 'opacity-60',
      )}
    >
      <header className="flex flex-wrap items-baseline gap-x-2">
        <h3 className="text-foreground font-medium">
          {preview ? 'Previewed on a Worker' : 'Resolved on a Worker'}
        </h3>
        <span className="text-foreground-alt/60">
          {draftNote(resolution.draftRevision ?? 0n, stale, resolving)}
        </span>
      </header>
      {preview && (
        <p className="text-warning max-w-prose">
          A preview, not the final board configuration. The Worker had no pinned
          board cross toolchain; a build resolves these options again with it.
        </p>
      )}

      <ChangedTable
        changed={resolution.changedSymbols ?? []}
        label={label}
        onSelect={onSelect}
      />
      <FragmentBlock resolution={resolution} label={label} />

      <KconfigDiagnostics
        diagnostics={resolution.diagnostics ?? []}
        label={`${label} diagnostics`}
        onSelect={onSelect}
      />

      <FactList dense>
        <FactRow
          label="Merged config"
          value={resolution.effectiveConfigDigest ?? ''}
        />
        <FactRow
          label="Baseline"
          value={resolution.baselineConfigDigest ?? ''}
        />
        {resolution.sourcePin?.revision && (
          <FactRow
            label="Source"
            value={pinLabel(resolution.sourcePin, label)}
            kind="text"
          />
        )}
      </FactList>
    </section>
  )
}

// draftNote says which draft a resolution answers.
function draftNote(
  revision: bigint,
  stale: boolean,
  resolving: boolean,
): string {
  if (!stale) return `for draft ${revision}`
  return `for draft ${revision}, an earlier draft${resolving ? '; resolving the current one' : ''}`
}

// ChangedTable lists each option the draft changes, its value and what set it.
function ChangedTable({
  changed,
  label,
  onSelect,
}: {
  changed: SymbolEntry[]
  label: string
  onSelect: (name: string) => void
}) {
  if (changed.length === 0) {
    return (
      <p className="text-foreground-alt/60">
        This draft changes no {label} option.
      </p>
    )
  }
  return (
    <table className="w-full table-fixed border-collapse">
      <caption className="sr-only">{label} options this draft changes</caption>
      <thead>
        <tr className="text-foreground-alt/60 text-left">
          <th className="w-2/5 py-1 font-normal">Symbol</th>
          <th className="w-1/6 py-1 font-normal">Value</th>
          <th className="py-1 font-normal">Set by</th>
        </tr>
      </thead>
      <tbody>
        {changed.map((s) => (
          <tr key={s.name} className="border-foreground/6 border-t">
            <td className="truncate py-1">
              <button
                type="button"
                onClick={() => onSelect(s.name ?? '')}
                title={s.name}
                className="focus-ring hover:text-brand min-h-viewer-press block max-w-full truncate rounded py-1 text-left font-mono"
              >
                {s.name}
              </button>
            </td>
            <td className="truncate py-1 font-mono tabular-nums">
              {s.effectiveValue || 'n'}
            </td>
            <td
              className="text-foreground-alt truncate py-1"
              title={setByLabel(s)}
            >
              {setByLabel(s)}
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}

// FragmentBlock shows the minimal fragment Save writes, where it goes, and
// whether the Worker confirmed it reproduces the resolved configuration.
function FragmentBlock({
  resolution,
  label,
}: {
  resolution: DomainResolution
  label: string
}) {
  const verified = resolution.roundtripVerified ?? false
  const fragment = resolution.minimalFragment ?? ''
  const Icon = verified ? LuCircleCheck : LuCircleAlert
  return (
    <div className="flex flex-col gap-1">
      <p className="text-foreground-alt">
        Saved to{' '}
        <span className="text-foreground font-mono">
          {resolution.fragmentTargetPath || 'the workspace override'}
        </span>
      </p>
      {fragment ? (
        <pre
          aria-label={`${label} fragment`}
          className="bg-foreground/4 text-foreground max-h-48 overflow-auto rounded p-2 font-mono"
        >
          {fragment}
        </pre>
      ) : (
        <p className="text-foreground-alt/60">The fragment is empty.</p>
      )}
      <p
        className={cn(
          'flex items-center gap-1.5',
          verified ? 'text-success' : 'text-warning',
        )}
      >
        <Icon aria-hidden className="size-3.5 shrink-0" />
        {verified
          ? 'The fragment reproduces the resolved configuration.'
          : 'The Worker could not confirm that this fragment reproduces the resolved configuration.'}
      </p>
    </div>
  )
}
