import type { ComponentProps, ReactNode, Ref } from 'react'

import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import {
  ViewerSide,
  type ViewerSideState,
} from '@s4wave/web/object/ViewerSide.js'
import { Button } from '@s4wave/web/ui/button.js'

import { GitToolbar } from './layout/GitToolbar.js'
import { ViewModeSelector } from './layout/ViewModeSelector.js'
import type { ViewMode } from './layout/route.js'
import { SelectedRefBar } from './refs/SelectedRefBar.js'

// GitViewerCenteredState centers a viewer's waiting, empty or narrow state.
// Its lines wrap inside the pane, and an object key breaks anywhere, so a long
// key never pushes the pane sideways.
export function GitViewerCenteredState({
  containerRef,
  title,
  subtitle,
  detail,
  action,
}: {
  containerRef?: Ref<HTMLDivElement>
  title: ReactNode
  subtitle?: ReactNode
  detail?: ReactNode
  action?: ReactNode
}) {
  return (
    <div
      ref={containerRef}
      className="flex h-full w-full min-w-0 flex-col items-center justify-center overflow-hidden px-4 text-center"
    >
      <div className="text-foreground max-w-prose text-sm font-semibold break-words">
        {title}
      </div>
      {subtitle && (
        <div className="text-foreground-alt mt-1 max-w-full font-mono text-xs break-all">
          {subtitle}
        </div>
      )}
      {detail && (
        <div className="text-foreground-alt/70 mt-2 max-w-prose text-xs leading-snug break-words">
          {detail}
        </div>
      )}
      {action}
    </div>
  )
}

// GitViewerFailureProps configures a GitViewerFailure.
interface GitViewerFailureProps {
  // testId sets the notice's data-testid.
  testId?: string
  // text is the plain lead-in and the error's own words, from gitErrorText.
  text: string
  // retry reads again; without it the notice offers no Retry.
  retry?: () => void
}

/**
 * GitViewerFailure is a failed read drawn as an alert ViewerNotice atop the
 * viewer's body, with Retry when reading again can succeed. The rest of the
 * body stays empty below it, in the file pane's colour.
 */
export function GitViewerFailure({
  testId,
  text,
  retry,
}: GitViewerFailureProps) {
  return (
    <div className="bg-file-back flex h-full min-h-0 w-full flex-1 flex-col overflow-hidden">
      <ViewerNotice
        testId={testId}
        role="alert"
        tone="alert"
        actions={
          retry ? (
            <Button variant="outline" size="xs" onClick={retry}>
              Retry
            </Button>
          ) : undefined
        }
      >
        {text}
      </ViewerNotice>
    </div>
  )
}

// GitViewerFrameProps configures a GitViewerFrame.
interface GitViewerFrameProps {
  containerRef?: Ref<HTMLDivElement>
  toolbarProps: ComponentProps<typeof GitToolbar>
  refBarProps?: ComponentProps<typeof SelectedRefBar>
  mode?: ViewMode
  onModeChange?: (mode: ViewMode) => void
  hasReadme?: boolean
  availableModes?: ViewMode[]
  // facts are the repository's FactRows. The toolbar's Details press opens
  // them wherever the frame has no side column.
  facts?: ReactNode
  // side shows the facts in a Repository side column from a 42rem pane,
  // starting open or as a rail, with Details only below 42rem.
  side?: ViewerSideState
  // onSideChange hears the column's Collapse and Expand, so the caller can
  // keep the column's state across a view without the column.
  onSideChange?: (side: ViewerSideState) => void
  // detailsOpen opens the Details popover on mount, for a fixture that
  // shows it.
  detailsOpen?: boolean
  children: ReactNode
}

/**
 * GitViewerFrame lays out a Git viewer: the toolbar, the selected ref's bar,
 * the view selector and the body. With facts, the toolbar carries Details,
 * and with side the ref bar, views and body sit beside a Repository side
 * column, so the facts show or are one press away at every pane width.
 */
export function GitViewerFrame({
  containerRef,
  toolbarProps,
  refBarProps,
  mode,
  onModeChange,
  hasReadme,
  availableModes,
  facts,
  side,
  onSideChange,
  detailsOpen,
  children,
}: GitViewerFrameProps) {
  // Draw the ref bar, the view selector and the body as one stack.
  const body = (
    <>
      {refBarProps && <SelectedRefBar {...refBarProps} />}
      {mode && onModeChange && (
        <ViewModeSelector
          mode={mode}
          onModeChange={onModeChange}
          hasReadme={!!hasReadme}
          availableModes={availableModes}
        />
      )}
      {children}
    </>
  )
  const sided = !!facts && !!side
  const details = facts
    ? { label: 'Repository', facts, narrow: sided, defaultOpen: detailsOpen }
    : undefined

  return (
    <div
      ref={containerRef}
      className="flex h-full w-full flex-col overflow-hidden"
    >
      <GitToolbar {...toolbarProps} details={details} />
      {sided ? (
        <ViewerSide
          label="Repository"
          facts={facts}
          initial={side}
          onChange={onSideChange}
        >
          {body}
        </ViewerSide>
      ) : (
        body
      )}
    </div>
  )
}
