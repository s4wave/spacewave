import { useCallback, useMemo, useReducer } from 'react'
import { LuActivity } from 'react-icons/lu'

import { isDesktop } from '@aptre/bldr'
import {
  useResourceValue,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import { resourceContent, resourceOf } from '@aptre/bldr-sdk/hooks/index.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { PromQuery, TargetTypeID } from '@s4wave/sdk/prom/prom.js'
import {
  PanelKind,
  PanelUnit,
  SetTargetMetaOp,
  type Panel,
  type TargetMeta,
} from '@s4wave/sdk/prom/prom.pb.js'
import { SetTargetMetaOpTypeID } from '@s4wave/sdk/prom/prom_typeid.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import type { SpaceContents } from '@s4wave/sdk/space/contents.js'
import {
  SessionContext,
  SpaceContentsContext,
} from '@s4wave/web/contexts/resource-contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { useSessionInfo } from '@s4wave/web/hooks/useSessionInfo.js'
import { useClock } from '@s4wave/web/hooks/useClock.js'
import { useOnlineStatus } from '@s4wave/web/hooks/useOnlineStatus.js'
import {
  useHeldTypedHandle,
  useWatchTypedHandle,
} from '@s4wave/web/hooks/useWatchTypedHandle.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'

import { PromPanel } from './PromPanel.js'
import { PromTargetSettingsForm } from './PromTargetSettingsForm.js'
import { PromTargetView } from './PromTargetView.js'
import { clockPeriodMs, defaultTimeRange, shortPeer } from './prom-view.js'
import { spaceMembers, targetAction, targetState } from './target-state.js'

export { TargetTypeID }

// PromTargetViewer shows a prom/target object: its configuration, its scrape
// state, and this Device's approval of it.
export function PromTargetViewer({
  objectInfo,
  worldState,
  spaceContents,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const handle = useWatchTypedHandle(
    worldState,
    objectKey,
    PromQuery,
    TargetTypeID,
  )
  const contextContents = SpaceContentsContext.useContext()

  // Past its reconnect backoff the watch fails. The target the watch last
  // served stays drawn under the failure and through the reload after the
  // failure.
  const value = handle.value
  const held = useHeldTypedHandle(handle, objectKey)
  if (held) {
    return (
      <TargetBody
        objectKey={objectKey}
        query={held.handle}
        live={held.live}
        lost={handle.error}
        retryHandle={handle.retry}
        contents={spaceContents ?? contextContents}
        worldState={worldState}
      />
    )
  }
  if (handle.error) {
    return (
      <ViewerStatus
        state="failed"
        message={`Could not read the Scrape target: ${handle.error.message}`}
        retry={handle.retry}
      />
    )
  }
  switch (value?.state) {
    case 'absent':
      return (
        <ViewerStatus
          state="failed"
          message="This Scrape target no longer exists."
        />
      )
    case 'no-handler':
      return isDesktop ? (
        <ViewerStatus state="waiting" what="the metrics plugin" />
      ) : (
        <ViewerStatus
          state="empty"
          icon={<LuActivity />}
          message="Scrape targets run on a desktop Device. Open this Space in the Spacewave desktop app to see and approve this target."
        />
      )
    default:
      return <ViewerStatus state="waiting" what="the Scrape target" />
  }
}

// TargetUi is the target viewer's local state: this Device's approval
// write, and whether the settings form is open.
type TargetUi = {
  approval:
    | { state: 'idle' }
    | { state: 'saving' }
    | { state: 'failed'; reason: string }
  editing: boolean
}

// TargetUiEvent moves the target viewer between states.
type TargetUiEvent =
  | { kind: 'saving' }
  | { kind: 'saved' }
  | { kind: 'failed'; reason: string }
  | { kind: 'edit-settings' }
  | { kind: 'close-settings' }

// reduceTargetUi applies one event to the target viewer's state.
function reduceTargetUi(ui: TargetUi, ev: TargetUiEvent): TargetUi {
  switch (ev.kind) {
    case 'saving':
      return { ...ui, approval: { state: 'saving' } }
    case 'saved':
      return { ...ui, approval: { state: 'idle' } }
    case 'failed':
      return { ...ui, approval: { state: 'failed', reason: ev.reason } }
    case 'edit-settings':
      return { ...ui, editing: true }
    case 'close-settings':
      return { ...ui, editing: false }
  }
}

const initialTargetUi: TargetUi = {
  approval: { state: 'idle' },
  editing: false,
}

// TargetBody follows the target's info and this Device's binding. Unless
// live, query is the last handle the watch served. The watch failed with
// lost or reloads: the targets watch stays failed over its last record, its
// Retry watches the handle, and the chart runs no query.
function TargetBody({
  objectKey,
  query,
  live,
  lost,
  retryHandle,
  contents,
  worldState,
}: {
  objectKey: string
  query: PromQuery
  live: boolean
  lost: Error | null
  retryHandle: () => void
  contents: Resource<SpaceContents>
  worldState: Resource<IWorldState>
}) {
  const container = SpaceContainerContext.useContextSafe()
  const canWrite = container?.canDeleteObjects ?? false
  const online = useOnlineStatus()
  const session = useResourceValue(SessionContext.useContext()) as
    | Session
    | undefined
  const myPeerId = useSessionInfo(session).peerId ?? ''
  const [ui, dispatch] = useReducer(reduceTargetUi, initialTargetUi)
  const approval = ui.approval

  // Follow the Space's members: the container's sharing state is a watch,
  // so a removed Device shows as departed without polling.
  const sharing = container?.spaceSharingState
  const members = useMemo(() => spaceMembers(sharing), [sharing])

  // Follow the targets and this Device's process bindings.
  const queryResource = useMemo(
    () =>
      resourceOf({
        value: query,
        loading: !live && !lost,
        error: lost,
        retry: lost ? retryHandle : noop,
      }),
    [query, live, lost, retryHandle],
  )
  const targets = useStreamingResource(
    queryResource,
    useCallback(
      (q: PromQuery, signal: AbortSignal) => q.watchTargets(signal),
      [],
    ),
    [],
    { reconnect: true },
  )
  const contentsState = useStreamingResource(
    contents,
    useCallback(
      (c: SpaceContents, signal: AbortSignal) => c.watchState({}, signal),
      [],
    ),
    [],
  )
  const approved =
    contentsState.value?.processBindings?.find((b) => b.objectKey === objectKey)
      ?.approved ?? false

  // Derive the state now. The clock moves a silent target to stale. Past
  // its reconnect backoff the targets watch fails and keeps its last record,
  // drawn under the failure.
  const targetsValue = resourceContent(targets)
  const info = targetsValue?.get(objectKey)
  const nowMs = useClock(clockPeriodMs)
  const state = targetState(info, approved, myPeerId, nowMs, members)
  const action = targetAction(state, approved, canWrite && isDesktop)

  // Approve or revoke this Device's binding.
  const contentsValue = contents.value
  const onAction = useCallback(async () => {
    if (!contentsValue) return
    dispatch({ kind: 'saving' })
    try {
      await contentsValue.setProcessBinding(
        objectKey,
        TargetTypeID,
        action !== 'stop',
      )
      dispatch({ kind: 'saved' })
    } catch (err) {
      dispatch({
        kind: 'failed',
        reason: err instanceof Error ? err.message : String(err),
      })
    }
  }, [contentsValue, objectKey, action])

  // Replace the target's settings with a typed World op, so any writer on
  // any Device edits them and every member sees the commit.
  const world = worldState.value
  const saveSettings = useCallback(
    async (meta: TargetMeta) => {
      if (!world) throw new Error('the Space is not open')
      await world.applyWorldOp(
        SetTargetMetaOpTypeID,
        SetTargetMetaOp.toBinary({ objectKey, meta }),
        '',
      )
    },
    [world, objectKey],
  )
  const editSettings = useCallback(
    () => dispatch({ kind: 'edit-settings' }),
    [],
  )
  const closeSettings = useCallback(
    () => dispatch({ kind: 'close-settings' }),
    [],
  )

  // Chart up and the scrape duration from this target's own series.
  const chartPanel = useMemo<Panel | null>(() => {
    const labels = info?.meta?.labels?.labels ?? []
    if (labels.length === 0) return null
    const sel = labels.map((l) => `${l.name}="${l.value}"`).join(',')
    return {
      id: 'scrape',
      title: 'Scrape duration',
      expr: `scrape_duration_seconds{${sel}}`,
      unit: PanelUnit.SECONDS,
      kind: PanelKind.CHART,
    }
  }, [info?.meta?.labels])

  const deviceName = useCallback(
    (peerId: string) =>
      peerId === myPeerId ? 'this Device' : `Device ${shortPeer(peerId)}`,
    [myPeerId],
  )

  const failure = targets.error ? (
    <ViewerStatus
      state="failed"
      message={`Could not read the Scrape target: ${targets.error.message}`}
      retry={targets.retry}
    />
  ) : null
  if (!targetsValue) {
    return failure ?? <ViewerStatus state="waiting" what="the Scrape target" />
  }
  return (
    <div className="flex h-full w-full flex-col">
      {failure}
      <div className="min-h-0 flex-1">
        <PromTargetView
          objectKey={objectKey}
          info={info}
          state={state}
          action={action}
          deviceName={deviceName}
          nowMs={nowMs}
          saving={approval.state === 'saving'}
          saveError={approval.state === 'failed' ? approval.reason : null}
          onAction={() => void onAction()}
          online={online}
          onEditSettings={canWrite ? editSettings : undefined}
          settings={
            canWrite && ui.editing ? (
              <PromTargetSettingsForm
                meta={info?.meta}
                online={online}
                onSave={saveSettings}
                onClose={closeSettings}
              />
            ) : null
          }
          chart={
            chartPanel && (state.state === 'up' || state.state === 'down') ? (
              <div className="max-w-2xl">
                <PromPanel
                  query={query}
                  live={live}
                  panel={chartPanel}
                  range={defaultTimeRange}
                  targets={targetsValue}
                  nowMs={nowMs}
                  hoverMs={null}
                  onHover={noop}
                />
              </div>
            ) : null
          }
        />
      </div>
    </div>
  )
}

// noop ignores a call.
function noop() {}
