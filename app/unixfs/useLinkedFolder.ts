import { useMemo } from 'react'

import {
  useResourceValue,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { DeviceHandle } from '@s4wave/sdk/device/device.js'
import { DeviceAvailabilityState } from '@s4wave/sdk/device/device.pb.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import { FlowgraphHandle } from '@s4wave/sdk/flowgraph/flowgraph.js'
import { FlowgraphPlacementKind } from '@s4wave/sdk/flowgraph/flowgraph.pb.js'
import { FlowgraphTypeID } from '@s4wave/sdk/flowgraph/flowgraph_typeid.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import { iriToKey, keyToIRI } from '@s4wave/sdk/world/graph-utils.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import { useSessionInfo } from '@s4wave/web/hooks/useSessionInfo.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'
import { useSessionSyncSummary } from '@s4wave/app/session/session-sync-status-context.js'

import {
  LinkedFolderNodeTypeID,
  parseControlLabel,
  parseLinkedNode,
  type LinkedFolderObservation,
} from './linked-folder-status.js'

// controlPredicate is sdk/flowgraph ControlPredicate: a Flowgraph controls
// the object at the edge's end through the node its label names.
const controlPredicate = '<flowgraph/controls>'

// flowgraphNodeKind is sdk/device DeviceCapabilityKindFlowgraphNode, the
// prefix of a placed node's capability ID.
const flowgraphNodeKind = 'flowgraph-node'

// LinkedFolder is the linked folder that writes a Drive and what this
// session observes of it.
export interface LinkedFolder {
  // folder is the folder's absolute path on the linking Device.
  folder: string
  // dest is the Drive path the folder links to, empty for the root.
  dest: string
  // observation is what this session observes of the folder.
  observation: LinkedFolderObservation
  // providerId is this session's provider, which decides whether this
  // Device keeps account replica copies the keep-full-copy switch drives.
  providerId: string
}

// NodeRef names a node of a Flowgraph.
interface NodeRef {
  flowgraphKey: string
  nodeId: string
}

// useLinkedFolder follows the linked folder that writes the Drive at
// driveKey, or returns null when no linked-folder node controls the Drive.
// It reads the one controls edge ending at the Drive, indexed by its object,
// on each World revision; then the Flowgraph holding that node, for its
// folder and placement; then the placed Device, for its availability and the
// node's capability.
export function useLinkedFolder(
  worldState: Resource<IWorldState>,
  driveKey: string,
): LinkedFolder | null {
  // Find the node controlling the Drive.
  const control = useWorldQuery(
    worldState,
    async (world, signal): Promise<NodeRef | null> => {
      if (!driveKey) return null
      const found = await world.lookupGraphQuads(
        undefined,
        controlPredicate,
        keyToIRI(driveKey),
        undefined,
        1,
        signal,
      )
      const edge = found.quads?.[0]
      const nodeId = parseControlLabel(edge?.label)
      if (!edge?.subject || !nodeId) return null
      return { flowgraphKey: iriToKey(edge.subject), nodeId }
    },
    [driveKey],
    {
      key: `linked-folder-control/${driveKey}`,
      equals: (a, b) =>
        a?.flowgraphKey === b?.flowgraphKey && a?.nodeId === b?.nodeId,
    },
  )
  const ref = control.value ?? null

  // Follow the Flowgraph for the node's folder and Device.
  const graphHandle = useAccessTypedHandle(
    worldState,
    ref?.flowgraphKey ?? null,
    FlowgraphHandle,
    FlowgraphTypeID,
  )
  const graph = useStreamingResource(
    graphHandle,
    (handle, signal) => handle.watch(signal),
    [],
    { reconnect: true },
  )
  const node = ref ? graph.value?.state?.nodes?.[ref.nodeId] : undefined
  const linked = node?.typeId === LinkedFolderNodeTypeID
  const deviceKey = linked
    ? (graph.value?.placements?.[ref?.nodeId ?? '']?.copies?.find(
        (copy) => copy.kind === FlowgraphPlacementKind.DEVICE,
      )?.objectKey ?? null)
    : null

  // Follow the placed Device.
  const deviceHandle = useAccessTypedHandle(
    worldState,
    deviceKey,
    DeviceHandle,
    DeviceTypeID,
  )
  const device = useStreamingResource(
    deviceHandle,
    (handle, signal) => handle.watchDeviceAvailability(signal),
    [],
    { reconnect: true },
  )

  // Learn who this session is and whether its Spaces live in Spacewave Cloud.
  const session = useResourceValue(SessionContext.useContext()) as
    | Session
    | undefined
  const info = useSessionInfo(session)
  const hold = useSessionSyncSummary().uploadHold

  const availability = device.value
  const capabilityId = ref
    ? `${flowgraphNodeKind}/${ref.flowgraphKey}/${ref.nodeId}`
    : ''
  const capability = availability?.device?.capabilities?.find(
    (cap) => cap.id === capabilityId,
  )
  const devicePeerId = availability?.device?.peerId ?? ''
  const folder = node?.parameters?.folder ?? ''
  const dest = node?.parameters?.path ?? ''
  const deviceName = availability?.device?.label || "the owner's Device"
  const online = availability?.state === DeviceAvailabilityState.ONLINE
  const linker = !!devicePeerId && devicePeerId === info.peerId
  const cloud = info.providerId === 'spacewave'
  const state = capability?.state
  const detail = capability?.detail

  return useMemo(() => {
    if (!linked || !availability) return null
    return {
      folder,
      dest,
      providerId: info.providerId,
      observation: {
        linker,
        online,
        node: parseLinkedNode(state, detail),
        hold: linker ? hold : 'none',
        deviceName,
        cloud,
      },
    }
  }, [
    linked,
    availability,
    folder,
    dest,
    linker,
    online,
    state,
    detail,
    hold,
    deviceName,
    cloud,
    info.providerId,
  ])
}
