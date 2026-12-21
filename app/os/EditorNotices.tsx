import type { ReactNode } from 'react'
import {
  LuCircleAlert,
  LuGitMerge,
  LuLoaderCircle,
  LuUndo2,
  LuUnplug,
} from 'react-icons/lu'

import type {
  ConflictEntry,
  SolveConflict,
  SolveFailed,
  SolveResolved,
} from '@go/github.com/s4wave/spacewave/os/workspace/authoring.pb.js'
import { cn } from '@s4wave/web/style/utils.js'

import {
  isBehind,
  solveStageText,
  type AuthoringModel,
} from './authoring-model.js'
import { KconfigDiagnostics } from './kconfig/KconfigDiagnostics.js'
import { pressClass } from './setup-styles.js'

/** EditorNoticesProps explains the draft's solve and save. */
export interface EditorNoticesProps {
  model: AuthoringModel
  // online is false while no Worker is reachable to resolve or save.
  online: boolean
  // behind holds a writer's two answers to a newer save over the draft's
  // base; a reader has none.
  behind?: BehindPresses
  // onSelect opens an option a diagnostic names.
  onSelect: (symbolName: string) => void
}

/** BehindPresses answer a newer save: keep the draft over it, or drop it. */
interface BehindPresses {
  onKeepMine: () => void
  onDiscard: () => void
}

type Tone = 'busy' | 'warn' | 'bad' | 'good' | 'muted'

const toneClass: Record<Tone, string> = {
  busy: 'text-foreground-alt',
  warn: 'text-warning',
  bad: 'text-destructive',
  good: 'text-success',
  muted: 'text-foreground-alt',
}

// Notice is one row under the bar: an icon, a statement and optional detail.
function Notice(props: {
  tone: Tone
  icon: ReactNode
  alert?: boolean
  children: ReactNode
  detail?: ReactNode
}) {
  return (
    <div
      role={props.alert ? 'alert' : 'status'}
      className="border-foreground/6 viewer-inset-x flex flex-col gap-1 border-b py-1.5 text-xs"
    >
      <p className={cn('flex items-center gap-2', toneClass[props.tone])}>
        <span aria-hidden className="flex shrink-0 [&_svg]:size-3.5">
          {props.icon}
        </span>
        <span className="max-w-prose min-w-0">{props.children}</span>
      </p>
      {props.detail && <div className="pl-5.5">{props.detail}</div>}
    </div>
  )
}

/**
 * EditorNotices explains, under the bar, what the editor is waiting on or
 * what went wrong: the Worker resolving the draft, no Worker online with the
 * draft kept, a save that met someone else's save, a failed solve with its
 * diagnostics, a resolution the Worker could not verify, a refused save, a
 * newer save over the draft's base and a resolved draft with no Worker left
 * to save it. The Build view states the build. A clean, resolved draft
 * draws nothing.
 */
export function EditorNotices({
  model,
  online,
  behind,
  onSelect,
}: EditorNoticesProps) {
  if (model.save.kind !== 'saving' && isBehind(model))
    return <BehindNotice presses={behind} />
  if (!online && model.dirty && model.solve.state?.case === 'resolved')
    return (
      <Notice tone="warn" icon={<LuUnplug />}>
        No OS host connected. Your draft is kept; Save returns when its host
        connects.
      </Notice>
    )
  return <SolveNotice model={model} onSelect={onSelect} />
}

// BehindNotice says someone saved over the draft's base and offers a
// writer the two ways forward: discard for the newer save, or keep the
// draft, which resolves it again against the newer save before Save.
function BehindNotice({ presses }: { presses?: BehindPresses }) {
  return (
    <Notice
      tone="warn"
      alert
      icon={<LuGitMerge />}
      detail={
        presses && (
          <div className="flex flex-wrap gap-2">
            <button
              type="button"
              onClick={presses.onKeepMine}
              className={pressClass}
            >
              <LuGitMerge aria-hidden />
              Keep my changes
            </button>
            <button
              type="button"
              onClick={presses.onDiscard}
              className={pressClass}
            >
              <LuUndo2 aria-hidden />
              Discard my changes
            </button>
          </div>
        )
      }
    >
      Someone saved this OS Config after your draft started. Save stays off
      until you keep your changes over theirs or discard yours.
    </Notice>
  )
}

const spinner = <LuLoaderCircle className="motion-safe:animate-spin" />

// SolveNotice explains the draft's solve and save: a save in flight leads,
// then the solve's own state.
function SolveNotice({
  model,
  onSelect,
}: {
  model: AuthoringModel
  onSelect: (symbolName: string) => void
}) {
  if (model.save.kind === 'saving') {
    return (
      <Notice tone="busy" icon={spinner}>
        Saving draft {String(model.save.revision)} to the OS Config.
      </Notice>
    )
  }
  const s = model.solve.state
  switch (s?.case) {
    case 'running':
      return <RunningNotice model={model} stage={s.value.stage ?? ''} />
    case 'stale':
      return <StaleNotice model={model} reason={s.value.reason ?? ''} />
    case 'conflict':
      return <ConflictNotice conflict={s.value} onSelect={onSelect} />
    case 'failed':
      return <FailedNotice failed={s.value} onSelect={onSelect} />
    case 'resolved':
      return <ResolvedNotice model={model} resolved={s.value} />
    default:
      return null
  }
}

// RunningNotice says which draft the Worker is resolving.
function RunningNotice({
  model,
  stage,
}: {
  model: AuthoringModel
  stage: string
}) {
  return (
    <Notice tone="busy" icon={spinner}>
      Resolving draft {String(model.draftRevision)}
      {stage ? `: ${solveStageText(stage)}` : ''}. Save turns on when the Worker
      resolves it.
    </Notice>
  )
}

// StaleNotice says no Worker answers and that the draft is kept.
function StaleNotice({
  model,
  reason,
}: {
  model: AuthoringModel
  reason: string
}) {
  return (
    <Notice tone="warn" icon={<LuUnplug />}>
      No OS host connected{reason ? ` (${reason})` : ''}. Your draft is kept and
      resolves when its host connects.
      {model.lastResolved ? ' Values shown are from an earlier draft.' : ''}
    </Notice>
  )
}

// ConflictNotice lists what someone else saved over the draft's base.
function ConflictNotice({
  conflict,
  onSelect,
}: {
  conflict: SolveConflict
  onSelect: (symbolName: string) => void
}) {
  const conflicts = conflict.conflicts ?? []
  return (
    <Notice
      tone="warn"
      alert
      icon={<LuGitMerge />}
      detail={
        <>
          {conflicts.length > 0 && <ConflictTable conflicts={conflicts} />}
          <KconfigDiagnostics
            diagnostics={conflict.diagnostics ?? []}
            label="Conflict details"
            onSelect={onSelect}
          />
        </>
      }
    >
      Someone saved this OS Config while you edited. Discard to take the saved
      version, or change an option to resolve your draft against it.
    </Notice>
  )
}

// ConflictTable shows each conflicting change before, in the draft and saved.
function ConflictTable({ conflicts }: { conflicts: ConflictEntry[] }) {
  return (
    <table className="w-full table-fixed">
      <caption className="sr-only">Conflicting changes</caption>
      <thead>
        <tr className="text-foreground-alt/60 text-left">
          <th className="w-2/5 font-normal">Changed</th>
          <th className="font-normal">Before</th>
          <th className="font-normal">Yours</th>
          <th className="font-normal">Saved</th>
        </tr>
      </thead>
      <tbody className="font-mono">
        {conflicts.map((c) => (
          <tr key={`${c.kind}:${c.domain}:${c.target}`}>
            <td className="truncate" title={c.target}>
              {c.target}
            </td>
            <td className="truncate">{c.baseValue || 'unset'}</td>
            <td className="truncate">{c.localValue || 'unset'}</td>
            <td className="truncate">{c.remoteValue || 'unset'}</td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}

// FailedNotice states why the Worker could not resolve the draft.
function FailedNotice({
  failed,
  onSelect,
}: {
  failed: SolveFailed
  onSelect: (symbolName: string) => void
}) {
  return (
    <Notice
      tone="bad"
      alert
      icon={<LuCircleAlert />}
      detail={
        <KconfigDiagnostics
          diagnostics={failed.diagnostics ?? []}
          label="Resolve problems"
          onSelect={onSelect}
        />
      }
    >
      The Worker could not resolve this draft
      {failed.message ? `: ${failed.message}` : '.'}
    </Notice>
  )
}

// ResolvedNotice explains a resolved draft that cannot save yet: a refused
// save, or a resolution the Worker could not verify.
function ResolvedNotice({
  model,
  resolved,
}: {
  model: AuthoringModel
  resolved: SolveResolved
}) {
  if (model.save.kind === 'failed') {
    return (
      <Notice tone="bad" alert icon={<LuCircleAlert />}>
        The draft was not saved: {model.save.message} Your draft is kept.
      </Notice>
    )
  }
  if (!model.dirty || (resolved.canSave ?? false)) return null
  return (
    <Notice tone="warn" icon={<LuCircleAlert />}>
      The Worker resolved this draft but could not confirm the saved fragments
      reproduce it. Save stays off; see the diagnostics in each domain.
    </Notice>
  )
}
