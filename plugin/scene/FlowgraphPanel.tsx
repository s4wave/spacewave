import { FlowgraphTypeID } from '@s4wave/sdk/flowgraph/flowgraph_typeid.pb.js'

import type { ResolvedFlowgraphOverlay } from './flowgraph-layer.js'
import type { PickedObject } from './marker-layer.js'

// FlowgraphPanel lists the nodes of the Scene's Flowgraph layer: unplaced
// nodes with no known position (listed instead of placed in 3D) and placed
// nodes sitting at their host positions. Selecting a node opens its host, or
// the Flowgraph when the node has no host assigned.
export function FlowgraphPanel({
  overlay,
  onOpen,
  onClose,
}: {
  overlay: ResolvedFlowgraphOverlay
  onOpen: (object: PickedObject) => void
  onClose?: () => void
}) {
  return (
    <div
      data-testid="flowgraph-overlay-panel"
      className="bg-background flex flex-col gap-2 rounded border p-2 text-xs"
    >
      <div className="flex items-center justify-between gap-2">
        <button
          type="button"
          className="font-medium underline"
          onClick={() =>
            onOpen({
              objectKey: overlay.flowgraphKey,
              objectType: FlowgraphTypeID,
            })
          }
        >
          {overlay.flowgraphName}
        </button>
        {onClose ? (
          <button
            type="button"
            className="text-foreground-alt hover:text-foreground underline"
            onClick={onClose}
          >
            Hide
          </button>
        ) : null}
      </div>

      {overlay.unplaced.length > 0 ? (
        <section aria-label="Unplaced nodes">
          <h3 className="text-foreground-alt mb-1 font-medium">
            Unplaced nodes ({overlay.unplaced.length})
          </h3>
          <ul
            data-testid="flowgraph-unplaced-nodes"
            className="flex flex-col gap-1"
          >
            {overlay.unplaced.map((node) => (
              <li key={node.id}>
                <button
                  type="button"
                  data-flowgraph-node={node.nodeId}
                  className="hover:bg-background-secondary flex w-full items-center justify-between gap-2 rounded px-2 py-1 text-left"
                  onClick={() =>
                    onOpen(
                      node.hostKey
                        ? {
                            objectKey: node.hostKey,
                            objectType: node.hostType,
                          }
                        : {
                            objectKey: overlay.flowgraphKey,
                            objectType: FlowgraphTypeID,
                          },
                    )
                  }
                >
                  <span className="font-mono">{node.nodeId}</span>
                  <span className="text-foreground-alt">
                    {node.hostKey
                      ? `${node.hostKey} · ${node.reason}`
                      : node.reason}
                  </span>
                </button>
              </li>
            ))}
          </ul>
        </section>
      ) : null}

      {overlay.placed.length > 0 ? (
        <section aria-label="Placed nodes">
          <h3 className="text-foreground-alt mb-1 font-medium">
            Placed nodes ({overlay.placed.length})
          </h3>
          <ul
            data-testid="flowgraph-placed-nodes"
            className="flex flex-col gap-1"
          >
            {overlay.placed.map((node) => (
              <li key={node.id}>
                <button
                  type="button"
                  data-flowgraph-node={node.nodeId}
                  className="hover:bg-background-secondary flex w-full items-center justify-between gap-2 rounded px-2 py-1 text-left"
                  onClick={() =>
                    onOpen({
                      objectKey: node.hostKey,
                      objectType: node.hostType,
                    })
                  }
                >
                  <span className="font-mono">{node.nodeId}</span>
                  <span className="text-foreground-alt">{node.hostKey}</span>
                </button>
              </li>
            ))}
          </ul>
        </section>
      ) : null}

      {overlay.placed.length === 0 && overlay.unplaced.length === 0 ? (
        <p className="text-foreground-alt">This Flowgraph has no nodes.</p>
      ) : null}
    </div>
  )
}
