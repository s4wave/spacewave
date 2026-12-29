import {
  FlowgraphPortDirection,
  type FlowgraphNode,
  type UpdateFlowgraphRequest,
} from '@s4wave/sdk/flowgraph/flowgraph.pb.js'

import { cableId } from './flowgraphGraph.js'

/** FlowgraphWizardNodeSpec declares one typed node created by a Flowgraph wizard. */
export interface FlowgraphWizardNodeSpec {
  id: string
  node: FlowgraphNode
}

/** FlowgraphWizardWireSpec declares one typed cable created by a Flowgraph wizard. */
export interface FlowgraphWizardWireSpec {
  outputNode: string
  outputPort: string
  inputNode: string
  inputPort: string
}

/** FlowgraphWizardSpec describes a wizard-created starting graph with no separate settings. */
export interface FlowgraphWizardSpec {
  name?: string
  nodes: readonly FlowgraphWizardNodeSpec[]
  wires: readonly FlowgraphWizardWireSpec[]
}

/**
 * buildWizardFlowgraphEdit emits one ordinary UpdateFlowgraphRequest with the
 * exact same node and cable structure as wiring two typed ports by hand. The
 * wizard keeps no separate settings after creating the graph.
 */
export function buildWizardFlowgraphEdit(
  spec: FlowgraphWizardSpec,
): UpdateFlowgraphRequest {
  const setNodes: Record<string, FlowgraphNode> = {}
  for (const entry of spec.nodes) {
    setNodes[entry.id] = entry.node
  }
  const setConnections: Record<
    string,
    {
      outputNode: string
      outputPort: string
      inputNode: string
      inputPort: string
    }
  > = {}
  for (const wire of spec.wires) {
    const id = cableId(
      { nodeId: wire.outputNode, port: wire.outputPort },
      { nodeId: wire.inputNode, port: wire.inputPort },
    )
    setConnections[id] = {
      outputNode: wire.outputNode,
      outputPort: wire.outputPort,
      inputNode: wire.inputNode,
      inputPort: wire.inputPort,
    }
  }
  return {
    ...(spec.name ? { name: spec.name } : {}),
    setNodes,
    setConnections,
  }
}

/**
 * buildTypedPairWizardEdit builds a standard two-node typed-port Flowgraph edit
 * suitable for comparing hand-wiring two typed ports against opening the same
 * graph from a wizard.
 */
export function buildTypedPairWizardEdit(options: {
  name?: string
  sourceId: string
  sourceTypeId: string
  outputPort: string
  targetId: string
  targetTypeId: string
  inputPort: string
  portTypeId: string
}): UpdateFlowgraphRequest {
  return buildWizardFlowgraphEdit({
    name: options.name,
    nodes: [
      {
        id: options.sourceId,
        node: {
          typeId: options.sourceTypeId,
          ports: [
            {
              name: options.outputPort,
              direction: FlowgraphPortDirection.OUTPUT,
              typeId: options.portTypeId,
            },
          ],
        },
      },
      {
        id: options.targetId,
        node: {
          typeId: options.targetTypeId,
          ports: [
            {
              name: options.inputPort,
              direction: FlowgraphPortDirection.INPUT,
              typeId: options.portTypeId,
            },
          ],
        },
      },
    ],
    wires: [
      {
        outputNode: options.sourceId,
        outputPort: options.outputPort,
        inputNode: options.targetId,
        inputPort: options.inputPort,
      },
    ],
  })
}
