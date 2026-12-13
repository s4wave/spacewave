import { type ReactNode, useMemo } from 'react'

import {
  ViewerBar,
  type ViewerBarAction,
  type ViewerBarChoice,
  type ViewerBarDetails,
} from '@s4wave/web/object/ViewerBar.js'
import { ViewerSide } from '@s4wave/web/object/ViewerSide.js'
import {
  ViewerStatus,
  type ViewerStatusProps,
} from '@s4wave/web/object/ViewerStatus.js'
import { useStateNamespace, useStateAtom } from '@s4wave/web/state/state.js'

import { StateBadge } from './StateBadge.js'

/** ForgeViewerTab provides a named view within a Forge viewer. */
export interface ForgeViewerTab {
  id: string
  label: string
  content: ReactNode
  // stream fills the pane edge to edge, for a log opened at its tail,
  // instead of the scrolling body.
  stream?: boolean
}

/** ForgeAction describes an action on a Forge viewer or its selected object. */
export interface ForgeAction {
  label: string
  icon?: ReactNode
  onClick: () => void
  variant?: 'default' | 'primary' | 'destructive'
  disabled?: boolean
}

/** ForgeViewerSide is the facts column a Forge viewer shows from 42rem. */
export interface ForgeViewerSide {
  // label names the column and the Details popover, such as "Job".
  label: string
  // facts are the FactRows the column and the popover list.
  facts: ReactNode
  // rail is the state glyphs the collapsed column keeps.
  rail?: ReactNode
}

interface ForgeViewerShellProps {
  icon: ReactNode
  title: string
  // state and stateLabels draw a StateBadge after the title. badge replaces
  // it with the viewer's own chip, such as an outcome.
  state?: number
  stateLabels?: Record<number, string>
  badge?: ReactNode
  // description is one muted line of what the object is.
  description?: ReactNode
  // tabs are the object's views. Two or more show as the bar's view choice.
  tabs?: ForgeViewerTab[]
  /** actions apply to the current viewer object; they join the bar. */
  actions?: ForgeAction[]
  /** headerActions are the bar's presses, such as object creation. */
  headerActions?: ViewerBarAction[]
  // notices sit under the bar: outcomes, waits and approvals.
  notices?: ReactNode
  // headerStatus is the older name for notices.
  headerStatus?: ReactNode
  // side puts the facts in a column beside the body from 42rem, and behind
  // the bar's Details press below it.
  side?: ForgeViewerSide
  // details are the facts behind the bar's Details press at every width,
  // for a viewer without a side column, such as a log.
  details?: ViewerBarDetails
  // status replaces the body while the entity cannot show: waiting for its
  // block, failed to read it, or empty.
  status?: ViewerStatusProps | null
  /**
   * stateKey is a stable object/viewer identity used to persist the view.
   */
  stateKey?: string
  children?: ReactNode
}

// stateChip draws a numeric state with its labels, when the viewer gives
// both.
function stateChip(state?: number, labels?: Record<number, string>) {
  if (!labels || state === undefined) return undefined
  return <StateBadge state={state} labels={labels} />
}

// viewChoice is the bar's View choice over the tabs, or undefined when there
// is only one view to show.
function viewChoice(
  tabs: ForgeViewerTab[] | undefined,
  active: ForgeViewerTab | null,
  onChange: (id: string) => void,
): ViewerBarChoice | undefined {
  if (!tabs || tabs.length < 2 || !active) return undefined
  return {
    label: 'View',
    options: tabs.map((t) => ({ id: t.id, label: t.label })),
    value: active.id,
    onChange,
    unfold: 'xl',
  }
}

/**
 * ForgeViewerShell lays out every Forge viewer as the house viewer pattern:
 * one bar with the title, status, description, the view choice and the
 * presses; notices under it; then the facts column beside the body. A view
 * marked stream fills the body for a log.
 */
export function ForgeViewerShell({
  icon,
  title,
  state,
  stateLabels,
  badge,
  description,
  tabs,
  actions,
  headerActions,
  notices,
  headerStatus,
  side,
  details,
  status,
  stateKey,
  children,
}: ForgeViewerShellProps) {
  // Keep the view selection in the viewer's personal state namespace.
  const ns = useStateNamespace(['forge-viewer', stateKey ?? title])
  const [activeTab, setActiveTab] = useStateAtom(ns, 'tab', '')

  const resolvedTab = useMemo(() => {
    if (!tabs?.length) return null
    return tabs.find((t) => t.id === activeTab) ?? tabs[0]
  }, [tabs, activeTab])

  // Join the viewer's object actions to the bar's presses.
  const barActions = useMemo(() => {
    const out: ViewerBarAction[] = [...(headerActions ?? [])]
    for (const a of actions ?? []) {
      out.push({
        id: a.label,
        label: a.label,
        icon: a.icon,
        onClick: a.onClick,
        variant: a.variant,
        disabled: a.disabled,
      })
    }
    return out
  }, [headerActions, actions])

  const chip = badge ?? stateChip(state, stateLabels)

  const barDetails: ViewerBarDetails | undefined = status
    ? undefined
    : side
      ? { label: side.label, facts: side.facts, narrow: true }
      : details

  const content = resolvedTab ? resolvedTab.content : children
  const body = resolvedTab?.stream ? (
    <div className="flex min-h-0 flex-1 flex-col">{content}</div>
  ) : (
    <div className="flex min-h-0 flex-1 flex-col overflow-y-auto">
      {content}
    </div>
  )

  // Apply the touch floor to viewer-supplied controls as well as shared chrome.
  return (
    <div
      data-testid="forge-viewer"
      className="bg-background-primary flex h-full w-full min-w-0 flex-col overflow-hidden pointer-coarse:[&_button]:min-h-11 pointer-coarse:[&_button]:min-w-11"
    >
      <ViewerBar
        icon={icon}
        title={title}
        state={chip}
        description={description}
        choice={
          status ? undefined : viewChoice(tabs, resolvedTab, setActiveTab)
        }
        actions={status ? undefined : barActions}
        details={barDetails}
      />
      {notices}
      {headerStatus}
      {status ? (
        <ViewerStatus {...status} />
      ) : side ? (
        <ViewerSide label={side.label} facts={side.facts} rail={side.rail}>
          {body}
        </ViewerSide>
      ) : (
        body
      )}
    </div>
  )
}
