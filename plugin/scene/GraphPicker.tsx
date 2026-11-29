import { useState } from 'react'

import { CameraTypeID } from '@s4wave/sdk/camera/camera_typeid.pb.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import { FlowgraphTypeID } from '@s4wave/sdk/flowgraph/flowgraph_typeid.pb.js'
import {
  SceneTypeID,
  SpatialTagTypeID,
} from '@s4wave/sdk/scene/scene_typeid.pb.js'

// graphTypes are the kinds of objects a graph layer can show, with whether a
// new layer shows them: the Space's Flowgraphs and the Devices they run on.
const graphTypes: readonly [string, string, boolean][] = [
  [FlowgraphTypeID, 'Flowgraphs', true],
  [DeviceTypeID, 'Devices', true],
  [CameraTypeID, 'Cameras', false],
  [SpatialTagTypeID, 'Tags', false],
  [SceneTypeID, 'Scenes', false],
]

// GraphPicker asks which kinds of objects the graph layer shows, and reports
// the chosen type ids.
export function GraphPicker({
  onPick,
}: {
  onPick: (typeIds: readonly string[]) => void
}) {
  const [chosen, setChosen] = useState(
    () => new Set(graphTypes.filter(([, , on]) => on).map(([id]) => id)),
  )
  const toggle = (id: string) =>
    setChosen((was) => {
      const next = new Set(was)
      if (!next.delete(id)) next.add(id)
      return next
    })
  return (
    <form
      aria-label="Add graph"
      className="flex flex-col gap-2 text-sm"
      onSubmit={(event) => {
        event.preventDefault()
        onPick(graphTypes.map(([id]) => id).filter((id) => chosen.has(id)))
      }}
    >
      {graphTypes.map(([id, label]) => (
        <label key={id} className="flex items-center gap-2">
          <input
            type="checkbox"
            checked={chosen.has(id)}
            onChange={() => toggle(id)}
          />
          {label}
        </label>
      ))}
      <button
        type="submit"
        className="self-start underline"
        disabled={chosen.size === 0}
      >
        Show the graph
      </button>
    </form>
  )
}
