import { LuCircleCheck, LuCircleDashed, LuUndo2 } from 'react-icons/lu'

import {
  SymbolType,
  ValueOrigin,
  type AssignmentRecord,
  type KconfigDomain,
  type KconfigEdit,
  type Prerequisite,
  type SymbolEntry,
} from '@go/github.com/s4wave/spacewave/os/kconfig/kconfig.pb.js'
import { cn } from '@s4wave/web/style/utils.js'

import {
  assignmentPlace,
  assignmentValue,
  originLabel,
  prerequisiteEdits,
} from './kconfig-symbols.js'

/** KconfigSymbolDetailProps shows why one symbol has its value. */
export interface KconfigSymbolDetailProps {
  domain: KconfigDomain
  entry: SymbolEntry
  // edit is the draft's pending edit of this symbol, if any.
  edit?: KconfigEdit
  editable: boolean
  // onEdit sends edits to the draft as one change.
  onEdit: (edits: KconfigEdit[]) => void
  // onSelect opens another symbol of the same domain.
  onSelect: (name: string) => void
}

const linkClass =
  'focus-ring text-foreground underline decoration-foreground/30 underline-offset-2 hover:decoration-foreground rounded-sm font-mono'

/**
 * KconfigSymbolDetail explains one symbol: its help, what it depends on, the
 * prerequisites that block it with a press that sets them together, every
 * assignment in merge order with the ones a later layer replaced, the
 * symbols it pulls in, and Reset for a workspace override.
 */
export function KconfigSymbolDetail(props: KconfigSymbolDetailProps) {
  const { domain, entry, edit, editable, onEdit, onSelect } = props
  const name = entry.name ?? ''
  const overridden =
    entry.effectiveOrigin === ValueOrigin.WORKSPACE_OVERRIDE ||
    (!!edit && !(edit.reset ?? false))

  return (
    <div className="border-foreground/6 bg-background-card/30 flex flex-col gap-3 rounded-md border px-3.5 py-3 text-xs">
      {entry.help && (
        <p className="text-foreground-alt/80 max-w-prose text-xs leading-relaxed whitespace-pre-wrap">
          {entry.help}
        </p>
      )}
      {edit && <PendingNote entry={entry} edit={edit} />}
      <PulledInNote entry={entry} onSelect={onSelect} />
      {(entry.dependsExpr || entry.blocked) && <DependencySection {...props} />}
      <AssignmentList assignments={entry.assignments ?? []} />
      <PullsIn names={entry.selects ?? []} onSelect={onSelect} />
      {overridden && editable && (
        <ResetButton
          baseline={entry.baselineValue ?? ''}
          onReset={() => onEdit([{ domain, symbolName: name, reset: true }])}
        />
      )}
    </div>
  )
}

// PulledInNote says which symbols select this one when Kconfig sets it as a
// side effect of the draft, so its value stays out of the saved fragment.
function PulledInNote({
  entry,
  onSelect,
}: {
  entry: SymbolEntry
  onSelect: (name: string) => void
}) {
  const by = entry.selectedBy ?? []
  if (!(entry.transitiveChange ?? false) || by.length === 0) return null
  return (
    <p className="text-foreground-alt/80">
      Pulled in by <SymbolLinks names={by} onSelect={onSelect} />. Kconfig sets
      it on every build, so the saved fragment leaves it out.
    </p>
  )
}

// PullsIn lists the symbols this one selects, when it selects any.
function PullsIn({
  names,
  onSelect,
}: {
  names: string[]
  onSelect: (name: string) => void
}) {
  if (names.length === 0) return null
  return (
    <p className="text-foreground-alt/70">
      Pulls in <SymbolLinks names={names} onSelect={onSelect} />
    </p>
  )
}

// ResetButton drops the workspace override so the inherited value returns.
function ResetButton({
  baseline,
  onReset,
}: {
  baseline: string
  onReset: () => void
}) {
  return (
    <button
      type="button"
      onClick={onReset}
      className="focus-ring text-foreground-alt hover:bg-foreground/5 hover:text-foreground h-viewer-press inline-flex items-center gap-1.5 self-start rounded px-2"
    >
      <LuUndo2 className="size-3.5" />
      {`Reset to inherited ${baseline || 'unset'}`}
    </button>
  )
}

// PendingNote says what a pending edit or reset asks and that Save waits
// for the Worker.
function PendingNote({
  entry,
  edit,
}: {
  entry: SymbolEntry
  edit: KconfigEdit
}) {
  return (
    <p className="text-foreground">
      {(edit.reset ?? false)
        ? `Reset pending: the inherited value ${entry.baselineValue || 'unset'} returns once the Worker resolves the draft.`
        : `You set ${entry.name} to ${edit.value || 'empty'}. Save stays off until a Worker resolves the draft.`}
    </p>
  )
}

// SymbolLinks lists symbol names as presses that open each one.
function SymbolLinks({
  names,
  onSelect,
}: {
  names: string[]
  onSelect: (name: string) => void
}) {
  return (
    <>
      {names.map((s, i) => (
        <span key={s}>
          {i > 0 && ', '}
          <button
            type="button"
            className={linkClass}
            onClick={() => onSelect(s)}
          >
            {s}
          </button>
        </span>
      ))}
    </>
  )
}

// DependencySection states what the symbol depends on, what blocks it, each
// prerequisite met or not, and the press that sets the unmet ones together
// with the symbol.
function DependencySection({
  domain,
  entry,
  edit,
  editable,
  onEdit,
  onSelect,
}: KconfigSymbolDetailProps) {
  const blocked = entry.blocked ?? false
  const unmet = (entry.prerequisites ?? []).filter(
    (p) => !(p.satisfied ?? false),
  )
  // The value a blocked symbol asks for: the person's request, else on.
  const wanted =
    (edit?.value ?? entry.requestedValue) ||
    (entry.type === SymbolType.TRISTATE ? 'm' : 'y')
  const what =
    unmet.length === 1 ? 'its prerequisite' : `${unmet.length} prerequisites`

  return (
    <section aria-label="Dependencies" className="flex flex-col gap-1.5">
      <h3 className="text-foreground font-medium select-none">
        {blocked ? 'Blocked' : 'Depends on'}
      </h3>
      <DependencyText
        blockingExpr={blocked ? (entry.blockingExpr ?? '') : ''}
        dependsExpr={entry.dependsExpr ?? ''}
      />
      <PrerequisiteList
        prerequisites={entry.prerequisites ?? []}
        onSelect={onSelect}
      />
      {blocked && unmet.length > 0 && editable && (
        <button
          type="button"
          onClick={() => onEdit(prerequisiteEdits(domain, entry, wanted))}
          className="focus-ring border-foreground/10 hover:bg-foreground/5 h-viewer-press self-start rounded border px-2"
        >
          {`Set ${what} and ${entry.name}=${wanted}`}
        </button>
      )}
    </section>
  )
}

// DependencyText states the expression that blocks the symbol and the one it
// depends on, each when present.
function DependencyText({
  blockingExpr,
  dependsExpr,
}: {
  blockingExpr: string
  dependsExpr: string
}) {
  return (
    <>
      {blockingExpr && (
        <p className="text-foreground-alt/80">
          Kconfig turns this option off because{' '}
          <code className="font-mono">{blockingExpr}</code> is not met.
        </p>
      )}
      {dependsExpr && (
        <p className="text-foreground-alt/70">
          depends on <code className="font-mono">{dependsExpr}</code>
        </p>
      )}
    </>
  )
}

// PrerequisiteList lists each prerequisite met or not, when there are any.
function PrerequisiteList({
  prerequisites,
  onSelect,
}: {
  prerequisites: Prerequisite[]
  onSelect: (name: string) => void
}) {
  if (prerequisites.length === 0) return null
  return (
    <ul className="flex flex-col">
      {prerequisites.map((p) => (
        <PrerequisiteRow key={p.symbolName} p={p} onSelect={onSelect} />
      ))}
    </ul>
  )
}

// PrerequisiteRow is one prerequisite: met or not, its name and prompt, and
// its current value with the value it needs.
function PrerequisiteRow({
  p,
  onSelect,
}: {
  p: Prerequisite
  onSelect: (name: string) => void
}) {
  const met = p.satisfied ?? false
  return (
    <li className="min-h-viewer-row grid-cols-icon-status-row grid items-center gap-1.5">
      {met ? (
        <LuCircleCheck aria-label="met" className="text-success size-3.5" />
      ) : (
        <LuCircleDashed
          aria-label="not met"
          className="text-warning size-3.5"
        />
      )}
      <span className="min-w-0 truncate">
        <button
          type="button"
          className={cn(linkClass, 'min-h-viewer-press inline-block py-1')}
          onClick={() => onSelect(p.symbolName ?? '')}
        >
          {p.symbolName}
        </button>
        {p.prompt && (
          <span className="text-foreground-alt/60"> {p.prompt}</span>
        )}
      </span>
      <span className="text-foreground-alt/70 font-mono tabular-nums">
        {p.currentValue || 'n'}
        {!met && ` needs ${p.requiredValue || 'y'}`}
      </span>
    </li>
  )
}

// AssignmentList lists every place that set the symbol, in merge order, a
// replaced one dimmed and struck through with the layer that replaced it.
function AssignmentList({ assignments }: { assignments: AssignmentRecord[] }) {
  if (assignments.length === 0) return null
  return (
    <section aria-label="Set by" className="flex flex-col gap-1.5">
      <h3 className="text-foreground font-medium select-none">
        Set by, in merge order
      </h3>
      <ol className="flex flex-col">
        {assignments.map((a) => {
          const shadowed = a.shadowed ?? false
          return (
            <li
              key={`${a.layerName}:${assignmentPlace(a)}:${a.origin}`}
              className={cn(
                'grid min-h-viewer-row grid-cols-kconfig-assignment items-center gap-2',
                shadowed && 'text-foreground-alt/70',
              )}
            >
              <span className="min-w-0 truncate">
                <span className={cn(!shadowed && 'text-foreground')}>
                  {a.layerName || originLabel(a.origin)}
                </span>
                <span className="text-foreground-alt/60 font-mono">
                  {' '}
                  {assignmentPlace(a)}
                </span>
                {shadowed && (
                  <span>
                    {' '}
                    replaced by {a.shadowedByLayer || 'a later layer'}
                  </span>
                )}
              </span>
              <span
                className={cn(
                  'truncate text-right font-mono tabular-nums',
                  shadowed && 'line-through',
                )}
              >
                {assignmentValue(a)}
              </span>
            </li>
          )
        })}
      </ol>
    </section>
  )
}
