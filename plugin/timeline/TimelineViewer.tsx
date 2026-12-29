import { useCallback, useState, useSyncExternalStore } from 'react'
import { LuClapperboard } from 'react-icons/lu'

import {
  useResource,
  useResourceValue,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import { FlowgraphHandle } from '@s4wave/sdk/flowgraph/flowgraph.js'
import {
  PutTrackOp,
  Timeline,
  type Track,
} from '@s4wave/sdk/timeline/timeline.pb.js'
import { PutTrackOpTypeID } from '@s4wave/sdk/timeline/timeline_typeid.pb.js'
import { TimelineRunServiceClient } from '@s4wave/sdk/timeline/runner/runner_srpc.pb.js'
import type { ObjectQuery } from '@s4wave/sdk/sync/object-query.js'
import { iriToKey, keyToIRI } from '@s4wave/sdk/world/graph-utils.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { useObjectQuery } from '@s4wave/web/sync/useObjectQuery.js'

import { ScenePreview } from './ScenePreview.js'
import { TimelineWorkspace } from './TimelineWorkspace.js'

// CONTROL_PREDICATE is the Flowgraph World edge recording exclusive control
// of one standing timeline-runner node over its Timeline object.
const CONTROL_PREDICATE = '<flowgraph/controls>'

// RUN_PORT is the Flowgraph stream port serving TimelineRunService.
const RUN_PORT = 'run'

// viewerCounter numbers fallback viewer IDs when crypto.randomUUID is absent.
let viewerCounter = 0

// subscribeBrowserOnline subscribes to browser online/offline transitions
// without polling timers.
function subscribeBrowserOnline(onStoreChange: () => void): () => void {
  if (typeof window === 'undefined') return () => {}
  window.addEventListener('online', onStoreChange)
  window.addEventListener('offline', onStoreChange)
  return () => {
    window.removeEventListener('online', onStoreChange)
    window.removeEventListener('offline', onStoreChange)
  }
}

// readBrowserOnline returns navigator.onLine or true outside a browser DOM.
function readBrowserOnline(): boolean {
  return typeof navigator === 'undefined' ? true : navigator.onLine
}

// createViewerId mints a stable identity for one mounted TimelineViewer tab.
function createViewerId(): string {
  if (typeof crypto !== 'undefined' && 'randomUUID' in crypto) {
    return `viewer/${crypto.randomUUID()}`
  }
  viewerCounter += 1
  return `viewer/${viewerCounter}`
}

// TimelineSnapshot pairs a decoded Timeline with its World object revision.
interface TimelineSnapshot {
  timeline: Timeline
  rev: bigint
}

// readTimeline decodes the Timeline block at the object's root along with its
// current object revision for optimistic track edits.
const readTimeline: ObjectQuery<TimelineSnapshot | null> = async (
  object,
  signal,
) => {
  const root = await object.getRootRef(signal)
  using cursor = await object.accessWorldState(root.rootRef, signal)
  const block = await cursor.getBlock({}, signal)
  return block.found && block.data
    ? { timeline: Timeline.fromBinary(block.data), rev: root.rev ?? 0n }
    : null
}

// decodeNodeId unquotes the Go strconv.Quote label stored on a
// <flowgraph/controls> graph quad.
function decodeNodeId(label: string | undefined): string {
  if (!label) return ''
  try {
    const parsed: unknown = JSON.parse(label)
    if (typeof parsed === 'string') return parsed
  } catch {
    // Fall back to raw label when not JSON-quoted.
  }
  return label
}

// TimelineViewer shows a spacewave/timeline object and connects to the
// standing timeline-runner Flowgraph service that controls it.
export default function TimelineViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const timelineKey = getObjectKey(objectInfo)
  const timeline = useObjectQuery(worldState, timelineKey, readTimeline)
  const world = useResourceValue(worldState)
  const [viewerId] = useState(createViewerId)
  const browserOnline = useSyncExternalStore(
    subscribeBrowserOnline,
    readBrowserOnline,
    () => true,
  )
  const onPutTrack = useCallback(
    async (track: Track, expectedRevision: bigint) => {
      if (!world) throw new Error('World state is unavailable.')
      const op = PutTrackOp.create({
        objectKey: timelineKey,
        track,
        timestamp: new Date(),
        expectedRevision,
      })
      await world.applyWorldOp(
        PutTrackOpTypeID,
        PutTrackOp.toBinary(op),
        '',
      )
    },
    [world, timelineKey],
  )

  // Resolve the standing timeline-runner Flowgraph node controlling this
  // Timeline and open its "run" SRPC stream port.
  const runnerResource = useResource(
    worldState,
    async (world, signal, cleanup) => {
      // Find the one Flowgraph node holding <flowgraph/controls> on timelineKey.
      if (!world || !timelineKey) return null
      const quads = await world.lookupGraphQuads(
        undefined,
        CONTROL_PREDICATE,
        keyToIRI(timelineKey),
        undefined,
        1,
        signal,
      )
      const edge = quads.quads?.[0]
      const flowgraphKey = edge?.subject ? iriToKey(edge.subject) : ''
      const nodeId = decodeNodeId(edge?.label)
      if (!flowgraphKey || !nodeId) return null

      // Access the Flowgraph resource and open the runner node's "run" stream port.
      const access = await world.accessTypedObject(flowgraphKey, signal)
      if (!access.resourceId) return null
      const ref = world.getResourceRef().createRef(access.resourceId)
      const flowgraph = cleanup(new FlowgraphHandle(ref))
      return new TimelineRunServiceClient(
        flowgraph.openNodePort(nodeId, RUN_PORT),
      )
    },
    [timelineKey],
  )
  const runClient = useResourceValue(runnerResource)
  const serviceNotice = runnerResource.error
    ? `Timeline runner unavailable: ${runnerResource.error.message}`
    : !runnerResource.loading && !runClient
      ? 'No timeline-runner service is attached to this Timeline'
      : null

  // Show the failed read, the wait, or an object without a Timeline block.
  if (timeline.error) {
    return (
      <ViewerStatus
        state="failed"
        message={`Could not read the Timeline: ${timeline.error.message}`}
        retry={timeline.retry}
      />
    )
  }
  if (timeline.loading && !timeline.value) {
    return <ViewerStatus state="waiting" what="the Timeline" rows={3} />
  }
  if (!timeline.value) {
    return (
      <ViewerStatus
        state="empty"
        message="This Timeline has no data yet"
        icon={<LuClapperboard />}
      />
    )
  }

  const online = browserOnline && Boolean(world) && !runnerResource.error

  return (
    <TimelineWorkspace
      timeline={timeline.value.timeline}
      timelineRevision={timeline.value.rev}
      onPutTrack={onPutTrack}
      runClient={runClient}
      holderId={viewerId}
      holderName="Operator"
      serviceNotice={serviceNotice}
      online={online}
      scenePane={<ScenePreview worldState={worldState} />}
    />
  )
}
