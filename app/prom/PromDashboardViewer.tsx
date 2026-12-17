import { useCallback, useMemo, useReducer, type ReactNode } from 'react'
import { LuChartLine, LuPlus } from 'react-icons/lu'

import { isDesktop } from '@aptre/bldr'
import { resourceContent, resourceOf } from '@aptre/bldr-sdk/hooks/index.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { PromDashboard, type PromTargets } from '@s4wave/sdk/prom/prom.js'
import { Dashboard, type Panel } from '@s4wave/sdk/prom/prom.pb.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { useClock } from '@s4wave/web/hooks/useClock.js'
import { useOnlineStatus } from '@s4wave/web/hooks/useOnlineStatus.js'
import {
  useHeldTypedHandle,
  useWatchTypedHandle,
} from '@s4wave/web/hooks/useWatchTypedHandle.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { localNavigation } from '@s4wave/web/router/history-router-context.js'
import { useNavigate, usePath } from '@s4wave/web/router/router-context.js'
import { cn } from '@s4wave/web/style/utils.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { EmptyState } from '@s4wave/web/ui/EmptyState.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { resourceStatus } from '@s4wave/web/object/viewer-status.js'
import { ErrorState } from '@s4wave/web/ui/ErrorState.js'

import { AlarmStrip } from '@s4wave/app/alarm/AlarmStrip.js'

import { PromPanel } from './PromPanel.js'
import { PromPanelEditor } from './PromPanelEditor.js'
import { PromPanelView } from './PromPanelView.js'
import { PromTargetForm } from './PromTargetForm.js'
import {
  clockPeriodMs,
  dashboardName,
  formatClock,
  latestScrapeMs,
  offlineNote,
  parseTimeRange,
  timeRanges,
  type TimeRange,
} from './prom-view.js'
import { DashboardTypeID } from '@s4wave/sdk/prom/prom_typeid.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'

import { watchDashboardObject } from './dashboard-object.js'

// PromDashboardViewer shows a prom/dashboard object under its Alarm strip.
// The plugin that answers its queries runs only on desktop Devices, so the
// viewer follows whether the plugin serves the object here. The strip reads
// the World and shows everywhere.
export function PromDashboardViewer(props: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(props.objectInfo)
  const container = SpaceContainerContext.useContextSafe()
  const openAlarm = useCallback(
    (key: string) => container?.navigateToObjects([key]),
    [container],
  )
  return (
    <div className="flex h-full w-full flex-col">
      <AlarmStrip
        worldState={props.worldState}
        dashboardKey={objectKey}
        onOpen={openAlarm}
      />
      <div className="min-h-0 flex-1">
        <DashboardHandle {...props} />
      </div>
    </div>
  )
}

// DashboardHandle follows whether the metrics plugin serves the Dashboard
// here and shows it when the plugin does. Past its reconnect backoff the
// watch fails. The Dashboard the watch last served stays mounted under the
// failure, so an open editor keeps its draft, and writes wait for the next
// handle.
function DashboardHandle({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const handle = useWatchTypedHandle(
    worldState,
    objectKey,
    PromDashboard,
    DashboardTypeID,
  )

  const value = handle.value
  const held = useHeldTypedHandle(handle, objectKey)
  if (held) {
    return (
      <DashboardBody
        name={dashboardName(objectKey)}
        dashboard={held.handle}
        live={held.live}
        lost={handle.error}
        retryHandle={handle.retry}
      />
    )
  }
  if (handle.error) {
    return (
      <ViewerStatus
        state="failed"
        message={`Could not read the Dashboard: ${handle.error.message}`}
        retry={handle.retry}
      />
    )
  }
  switch (value?.state) {
    case 'absent':
      return (
        <ViewerStatus
          state="failed"
          message="This Dashboard no longer exists."
        />
      )
    case 'no-handler':
      return (
        <DashboardTitles
          name={dashboardName(objectKey)}
          objectKey={objectKey}
          worldState={worldState}
        />
      )
    default:
      return <ViewerStatus state="waiting" what="the Dashboard" />
  }
}

// noHandlerStatus is what the Dashboard says while no metrics plugin serves
// it here: a desktop Device is starting its plugin, and a browser-only
// Device has none. Over panel titles it is compact, one line tall, so the
// waiting skeleton does not push the titles out of the pane.
function noHandlerStatus(compact: boolean) {
  return isDesktop ? (
    <ViewerStatus
      state="waiting"
      what="the metrics plugin"
      rows={compact ? 0 : undefined}
    />
  ) : (
    <ViewerStatus
      state="empty"
      icon={<LuChartLine />}
      message="Metrics queries run on a desktop Device. Open this Space in the Spacewave desktop app to see these panels."
    />
  )
}

// DashboardTitles shows the Dashboard while no metrics plugin serves it
// here. The Dashboard is a World object, so its title and each panel's title
// read from the World over a quiet placeholder of the panel's height, under
// the no-handler status. The panels fill in place when a plugin answers.
function DashboardTitles({
  name,
  objectKey,
  worldState,
}: {
  name: string
  objectKey: string
  worldState: Resource<IWorldState>
}) {
  const online = useOnlineStatus()
  const range = parseTimeRange(usePath())
  const navigate = useNavigate()
  const nowMs = useClock(clockPeriodMs)
  const setRange = useCallback(
    (r: TimeRange) => navigate(localNavigation({ path: `/${r.id}` })),
    [navigate],
  )

  // Follow the Dashboard object at each World revision.
  const dash = useStreamingResource(
    worldState,
    useCallback(
      (w: IWorldState, signal: AbortSignal) =>
        watchDashboardObject(w, objectKey, signal),
      [objectKey],
    ),
    [objectKey],
    { equals: Dashboard.equals },
  )
  const panels = dash.value?.panels ?? []
  return (
    <div className="bg-background-primary flex h-full w-full flex-col">
      <DashboardHeader
        name={name}
        targets={null}
        online={online}
        range={range}
        onRange={setRange}
      />
      {panels.length === 0 ? (
        <div className="min-h-0 flex-1">{noHandlerStatus(false)}</div>
      ) : (
        <div className="min-h-0 flex-1 overflow-auto">
          {noHandlerStatus(true)}
          <div className="@container p-4">
            <div className="grid gap-4 @3xl:grid-cols-2 @7xl:grid-cols-3">
              {panels.map((panel) => (
                <PromPanelView
                  key={panel.id}
                  panel={panel}
                  answer={{ state: 'loading' }}
                  rangeLabel={range.id}
                  stale={[]}
                  nowMs={nowMs}
                  width={0}
                  hoverMs={null}
                  onHover={noop}
                />
              ))}
            </div>
          </div>
        </div>
      )}
    </div>
  )
}

// DashboardHeader is the Dashboard's name, when its targets last updated or
// the offline note, the time range, and a writer's actions.
function DashboardHeader({
  name,
  targets,
  online,
  range,
  onRange,
  children,
}: {
  name: string
  targets: PromTargets | null
  online: boolean
  range: TimeRange
  onRange: (r: TimeRange) => void
  children?: ReactNode
}) {
  return (
    <header className="border-foreground/8 flex h-11 shrink-0 items-center gap-3 border-b px-4">
      <div className="flex min-w-0 items-baseline gap-2.5">
        <h2 className="text-foreground flex min-w-0 items-center gap-2 self-center text-sm font-semibold select-none">
          <LuChartLine
            className="text-text-muted size-4 shrink-0"
            aria-hidden
          />
          <span className="truncate">{name}</span>
        </h2>
        <UpdatedAt targets={targets} online={online} />
      </div>
      <div
        className="bg-foreground/5 ml-auto flex items-center rounded-md p-0.5"
        role="group"
        aria-label="Time range"
      >
        {timeRanges.map((r) => (
          <button
            key={r.id}
            type="button"
            aria-pressed={r.id === range.id}
            onClick={() => onRange(r)}
            className={cn(
              'focus-visible:outline-brand h-6 min-w-9 rounded px-2 text-xs font-medium tabular-nums transition-colors duration-150 focus-visible:outline-1',
              r.id === range.id
                ? 'bg-background-tertiary text-foreground shadow-sm'
                : 'text-text-muted hover:text-foreground',
            )}
          >
            {r.id}
          </button>
        ))}
      </div>
      {children}
    </header>
  )
}

// View is the Dashboard's local state: what the writer is editing, the
// shared hover time, and the outcome of the last panel action.
type View = {
  editing:
    | { state: 'none' }
    | { state: 'panel'; panelId: string | null }
    | { state: 'target' }
  hoverMs: number | null
  actionError: string | null
}

// ViewEvent moves the Dashboard view between states.
type ViewEvent =
  | { kind: 'edit-panel'; panelId: string | null }
  | { kind: 'add-target' }
  | { kind: 'close' }
  | { kind: 'hover'; ms: number | null }
  | { kind: 'action-failed'; reason: string }
  | { kind: 'action-done' }

// reduce applies one event to the view.
function reduce(view: View, ev: ViewEvent): View {
  switch (ev.kind) {
    case 'edit-panel':
      return { ...view, editing: { state: 'panel', panelId: ev.panelId } }
    case 'add-target':
      return { ...view, editing: { state: 'target' } }
    case 'close':
      return { ...view, editing: { state: 'none' } }
    case 'hover':
      return view.hoverMs === ev.ms ? view : { ...view, hoverMs: ev.ms }
    case 'action-failed':
      return { ...view, actionError: ev.reason }
    case 'action-done':
      return view.actionError === null ? view : { ...view, actionError: null }
  }
}

const initialView: View = {
  editing: { state: 'none' },
  hoverMs: null,
  actionError: null,
}

// DashboardBody shows the Dashboard named name and its panels over the time range in the
// view's path, rerunning them as targets commit. Unless live, dashboard is
// the last handle the watch served, which failed with lost or reloads: the
// records and any open editor stay, drawn under the failure, and no query
// or write is offered.
function DashboardBody({
  name,
  dashboard,
  live,
  lost,
  retryHandle,
}: {
  name: string
  dashboard: PromDashboard
  live: boolean
  lost: Error | null
  retryHandle: () => void
}) {
  const container = SpaceContainerContext.useContextSafe()
  const online = useOnlineStatus()
  const canSave = live
  const canWrite = (container?.canDeleteObjects ?? false) && canSave && online
  const range = parseTimeRange(usePath())
  const navigate = useNavigate()
  const [view, dispatch] = useReducer(reduce, initialView)
  const nowMs = useClock(clockPeriodMs)

  // Follow the Dashboard and the Space's targets. A lost handle fails both
  // watches over their last records, and their Retry watches the handle.
  // Both watches stay failed over those records while the handle reloads,
  // until the next handle's watches yield.
  const dashResource = useMemo(
    () =>
      resourceOf({
        value: dashboard,
        loading: !live && !lost,
        error: lost,
        retry: lost ? retryHandle : noop,
      }),
    [dashboard, live, lost, retryHandle],
  )
  const dash = useStreamingResource(
    dashResource,
    useCallback(
      (d: PromDashboard, signal: AbortSignal) => d.watchDashboard(signal),
      [],
    ),
    [],
    { equals: Dashboard.equals, reconnect: true },
  )
  const targets = useStreamingResource(
    dashResource,
    useCallback(
      (d: PromDashboard, signal: AbortSignal) => d.watchTargets(signal),
      [],
    ),
    [],
    { reconnect: true },
  )
  // Past their reconnect backoff the watches fail and keep their last
  // records, drawn under the failure notice.
  const dashValue = resourceContent(dash)
  const targetsValue = resourceContent(targets)
  const failure = resourceStatus('the Dashboard', dash, targets)
  const panels = dashValue?.panels ?? []

  // Run a panel action, keeping its failure on screen.
  const act = useCallback(async (fn: () => Promise<void>) => {
    try {
      await fn()
      dispatch({ kind: 'action-done' })
    } catch (err) {
      dispatch({
        kind: 'action-failed',
        reason: err instanceof Error ? err.message : String(err),
      })
    }
  }, [])
  const onHover = useCallback(
    (ms: number | null) => dispatch({ kind: 'hover', ms }),
    [],
  )
  const openTarget = useCallback(
    (key: string) => container?.navigateToObjects([key]),
    [container],
  )
  const closeEditor = useCallback(() => dispatch({ kind: 'close' }), [])
  const setRange = useCallback(
    (r: TimeRange) => navigate(localNavigation({ path: `/${r.id}` })),
    [navigate],
  )

  const editing = view.editing
  const editingPanelId = editing.state === 'panel' ? editing.panelId : undefined
  const status = renderStatus()
  const body = status ? null : renderBody()
  const notice = !status && failure ? <ViewerStatus {...failure} /> : null
  return (
    <div className="bg-background-primary flex h-full w-full flex-col">
      <DashboardHeader
        name={name}
        targets={targetsValue}
        online={online}
        range={range}
        onRange={setRange}
      >
        {canWrite && panels.length > 0 ? (
          <DashboardButton
            icon={<LuPlus className="size-3.5" />}
            onClick={() => dispatch({ kind: 'edit-panel', panelId: null })}
          >
            Add panel
          </DashboardButton>
        ) : null}
      </DashboardHeader>
      {view.actionError ? (
        <div className="px-4 pt-3">
          <ErrorState
            variant="inline"
            title="Could not save the Dashboard"
            message={view.actionError}
          />
        </div>
      ) : null}
      {notice}
      {status ? (
        <div className="min-h-0 flex-1">{status}</div>
      ) : (
        <div className="min-h-0 flex-1 overflow-auto p-4">{body}</div>
      )}
    </div>
  )

  // renderStatus renders the Dashboard's read state until the Dashboard and
  // its targets arrive, flush with the pane under the Dashboard's header. The
  // body needs both records, so a failure of either replaces the body until
  // both arrive. After both arrive, the failure is a notice above the kept
  // records.
  function renderStatus() {
    if (dashValue && targetsValue) return null
    if (failure) return <ViewerStatus {...failure} />
    return <ViewerStatus state="waiting" what="the Dashboard" />
  }

  // renderBody renders the Dashboard once it and its targets arrive.
  function renderBody() {
    // Draw nothing until the status gives way to both records. Kept records
    // under a failure make no empty claim.
    if (!dashValue || !targetsValue) return null
    const failed = failure?.state === 'failed'
    if (editing.state === 'target') {
      return (
        <PromTargetForm
          dashboard={dashboard}
          canSave={canSave}
          online={online}
          onCancel={closeEditor}
          onCreated={(key) => {
            closeEditor()
            openTarget(key)
          }}
        />
      )
    }
    if (targetsValue.size === 0 && !failed) {
      return (
        <EmptyState
          icon={<LuChartLine className="text-foreground-alt size-5" />}
          title="No Scrape targets in this Space yet."
          action={
            canWrite
              ? {
                  label: 'Add Scrape target',
                  onClick: () => dispatch({ kind: 'add-target' }),
                }
              : undefined
          }
        />
      )
    }
    if (panels.length === 0 && editingPanelId === undefined && !failed) {
      return (
        <EmptyState
          icon={<LuChartLine className="text-foreground-alt size-5" />}
          title="This Dashboard has no panels."
          action={
            canWrite
              ? {
                  label: 'Add panel',
                  onClick: () =>
                    dispatch({ kind: 'edit-panel', panelId: null }),
                }
              : undefined
          }
        />
      )
    }

    const editedRemoved =
      typeof editingPanelId === 'string' &&
      !panels.some((p) => p.id === editingPanelId)
    return (
      <div className="@container">
        <div className="grid gap-4 @3xl:grid-cols-2 @7xl:grid-cols-3">
          {panels.map((panel, i) =>
            panel.id === editingPanelId ? (
              <PromPanelEditor
                key={panel.id}
                dashboard={dashboard}
                live={live}
                panel={panel}
                removed={false}
                online={online}
                targets={targetsValue}
                range={range}
                nowMs={nowMs}
                onClose={closeEditor}
              />
            ) : (
              <PromPanel
                key={panel.id}
                query={dashboard}
                live={live}
                panel={panel}
                range={range}
                targets={targetsValue}
                nowMs={nowMs}
                hoverMs={view.hoverMs}
                onHover={onHover}
                onOpenTarget={openTarget}
                actions={canWrite ? panelActions(panel, i) : undefined}
              />
            ),
          )}
          {editingPanelId === null || editedRemoved ? (
            <PromPanelEditor
              key={editingPanelId ?? 'new'}
              dashboard={dashboard}
              live={live}
              panel={null}
              removed={editedRemoved}
              online={online}
              targets={targetsValue}
              range={range}
              nowMs={nowMs}
              onClose={closeEditor}
            />
          ) : null}
        </div>
      </div>
    )
  }

  // panelActions returns a writer's actions on the panel at index.
  function panelActions(panel: Panel, index: number) {
    const id = panel.id ?? ''
    return {
      onEdit: () => dispatch({ kind: 'edit-panel', panelId: id }),
      onMoveUp:
        index > 0
          ? () => void act(() => dashboard.movePanel(id, index - 1))
          : undefined,
      onMoveDown:
        index < panels.length - 1
          ? () => void act(() => dashboard.movePanel(id, index + 1))
          : undefined,
      onRemove: () => void act(() => dashboard.removePanel(id)),
    }
  }
}

// UpdatedAt shows when the latest target commit landed. Offline, it says
// the answers come from the samples synced until then.
function UpdatedAt({
  targets,
  online,
}: {
  targets: PromTargets | null
  online: boolean
}) {
  const latest = latestScrapeMs(targets?.values() ?? [])
  if (!online) {
    return (
      <span
        role="status"
        className="text-warning truncate text-xs tabular-nums"
      >
        {offlineNote(latest)}
      </span>
    )
  }
  if (latest === 0) return null
  return (
    <span className="text-text-muted truncate text-xs tabular-nums">
      Updated {formatClock(latest)}
    </span>
  )
}

// noop is the retry of a resource that cannot fail.
function noop() {}
