import { useState } from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { FlowgraphTypeID } from '@s4wave/sdk/flowgraph/flowgraph_typeid.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

// FlowgraphPicker lists Flowgraphs in the Space and accepts a Flowgraph key so
// a writer can draw a Flowgraph over the Scene.
export function FlowgraphPicker({
  worldState,
  onPick,
}: {
  worldState: Resource<IWorldState>
  onPick: (flowgraphKey: string) => void
}) {
  const [customKey, setCustomKey] = useState('')
  const flowgraphs = useStreamingResource(
    worldState,
    async function* (world, signal) {
      yield await world.listObjectsWithType(FlowgraphTypeID, signal)
    },
    [],
  )

  return (
    <div aria-label="Add Flowgraph" className="flex flex-col gap-2 text-sm">
      {flowgraphs.error ? (
        <p role="alert" className="text-destructive">
          Could not list Flowgraphs: {flowgraphs.error.message}
        </p>
      ) : !flowgraphs.value ? (
        <p className="text-foreground-alt">Finding Flowgraphs</p>
      ) : flowgraphs.value.length === 0 ? (
        <p className="text-foreground-alt">This Space has no Flowgraphs yet.</p>
      ) : (
        <ul aria-label="Flowgraphs" className="flex flex-col gap-1">
          {flowgraphs.value.map((key) => (
            <li key={key}>
              <button
                type="button"
                className="hover:bg-background-secondary w-full rounded px-2 py-1 text-left"
                onClick={() => onPick(key)}
              >
                {key}
              </button>
            </li>
          ))}
        </ul>
      )}
      <form
        className="flex gap-2 border-t pt-2"
        onSubmit={(event) => {
          event.preventDefault()
          const trimmed = customKey.trim()
          if (trimmed) onPick(trimmed)
        }}
      >
        <input
          type="text"
          aria-label="Flowgraph key"
          placeholder="flowgraph/name"
          className="bg-background flex-1 rounded border px-2 py-1 text-xs"
          value={customKey}
          onChange={(event) => setCustomKey(event.target.value)}
        />
        <button
          type="submit"
          className="underline"
          disabled={customKey.trim().length === 0}
        >
          Draw Flowgraph
        </button>
      </form>
    </div>
  )
}
