import { useMemo } from 'react'
import { LuBox } from 'react-icons/lu'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { SceneTypeID } from '@s4wave/sdk/scene/scene_typeid.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { ObjectViewer } from '@s4wave/web/object/ObjectViewer.js'
import type { ObjectInfo } from '@s4wave/web/object/object.pb.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import {
  useStateAtom,
  useStateNamespace,
} from '@s4wave/web/state/persist-store.js'

// ScenePreview is the Scene split beside a Timeline: a picker over the
// Space's Scenes and the picked Scene's own viewer, live. The pick persists
// with the Timeline viewer's state.
export function ScenePreview({
  worldState,
}: {
  worldState: Resource<IWorldState>
}) {
  const ns = useStateNamespace(['timeline'])
  const [picked, setPicked] = useStateAtom(ns, 'scene', '')
  const scenes = useStreamingResource(
    worldState,
    async function* (world, signal) {
      yield await world.listObjectsWithType(SceneTypeID, signal)
    },
    [],
  )
  const keys = scenes.value ?? []
  const sceneKey = keys.includes(picked) ? picked : (keys[0] ?? '')
  const info: ObjectInfo = useMemo(
    () => ({
      info: { case: 'worldObjectInfo', value: { objectKey: sceneKey } },
    }),
    [sceneKey],
  )

  // Show the wait, the failure, or the empty Space before any Scene.
  let body
  if (scenes.error) {
    body = (
      <ViewerStatus
        state="failed"
        message={`Could not list Scenes: ${scenes.error.message}`}
        retry={scenes.retry}
      />
    )
  } else if (scenes.loading && !scenes.value) {
    body = <ViewerStatus state="waiting" what="the Scenes" rows={0} />
  } else if (!sceneKey) {
    body = (
      <ViewerStatus
        state="empty"
        message="This Space has no Scene to preview"
        icon={<LuBox />}
      />
    )
  } else {
    body = (
      <ObjectViewer
        objectInfo={info}
        worldState={worldState}
        stateNamespace={['timeline-scene', sceneKey]}
      />
    )
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      {keys.length > 1 && (
        <select
          aria-label="Scene"
          className="border-border bg-background-secondary text-foreground m-2 rounded border px-2 py-1 text-xs"
          value={sceneKey}
          onChange={(e) => setPicked(e.target.value)}
        >
          {keys.map((key) => (
            <option key={key} value={key}>
              {key}
            </option>
          ))}
        </select>
      )}
      <div className="min-h-0 flex-1">{body}</div>
    </div>
  )
}
