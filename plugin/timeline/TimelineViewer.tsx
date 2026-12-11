import { LuClapperboard } from 'react-icons/lu'

import { Timeline } from '@s4wave/sdk/timeline/timeline.pb.js'
import type { ObjectQuery } from '@s4wave/sdk/sync/object-query.js'
import { accessObjectRootWorldState } from '@s4wave/sdk/world/utils.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { useObjectQuery } from '@s4wave/web/sync/useObjectQuery.js'

import { ScenePreview } from './ScenePreview.js'
import { TimelineWorkspace } from './TimelineWorkspace.js'

// readTimeline decodes the Timeline block at the object's root.
const readTimeline: ObjectQuery<Timeline | null> = async (object, signal) => {
  using cursor = await accessObjectRootWorldState(object, signal)
  const block = await cursor.getBlock({}, signal)
  return block.found && block.data ? Timeline.fromBinary(block.data) : null
}

// TimelineViewer shows a spacewave/timeline object: its tracks and segments
// on an SMPTE ruler, the transport that simulates or runs it, and a Scene
// preview beside it. The run's transport is local to the viewer.
export default function TimelineViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const timelineKey = getObjectKey(objectInfo)
  const timeline = useObjectQuery(worldState, timelineKey, readTimeline)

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

  return (
    <TimelineWorkspace
      timeline={timeline.value}
      scenePane={<ScenePreview worldState={worldState} />}
    />
  )
}
