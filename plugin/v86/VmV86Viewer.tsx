import { useCallback } from 'react'

import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { useObjectName } from '@s4wave/web/object/object-viewer-context.js'
import {
  useResource,
  useResourceValue,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { formatV86ImageLabel, readV86Image } from '@s4wave/app/vm/v86-images.js'
import { SpaceContentsContext } from '@s4wave/web/contexts/resource-contexts.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'
import { resourceContent } from '@aptre/bldr-sdk/hooks/index.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import type { SpaceContents } from '@s4wave/sdk/space/contents.js'
import { SetV86StateOp, VmState, VmV86 } from '@s4wave/sdk/vm/v86.pb.js'
import { keyToIRI, iriToKey } from '@s4wave/sdk/world/graph-utils.js'
import { listObjectsWithType } from '@s4wave/sdk/world/types/types.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { PRED_V86_IMAGE } from '@s4wave/sdk/vm/vmv86.js'
import {
  SetV86StateOpTypeID,
  VmV86TypeID,
} from '@s4wave/sdk/vm/v86_typeid.pb.js'

import { VmHeader } from '@s4wave/app/vm/VmHeader.js'
import { useVmRequest, watchVmObject } from '@s4wave/app/vm/vm-object.js'

import { VmMachineCard, type OverrideSlot } from './VmMachineCard.js'
import { VmRunningView } from './VmRunningView.js'
import { FSNodeTypeID } from '@go/github.com/s4wave/spacewave/db/unixfs/block/fstree_typeid.pb.js'

// overridePredicate links a VmV86 to a per-asset override, which takes
// precedence over the V86Image's asset when the VM boots. Mirrors sdk/vm
// PredV86{Kernel,Rootfs,Bios,Wasm}Override, bare IRIs like PRED_V86_IMAGE.
const overridePredicate: Record<OverrideSlot, string> = {
  kernel: 'v86/kernel-override',
  rootfs: 'v86/rootfs-override',
  bios: 'v86/bios-override',
  wasm: 'v86/wasm-override',
}

// VmEdges are the objects a VM boots from.
interface VmEdges {
  imageKey: string
  // imageLabel is the linked image display name, or "" when the image has
  // no readable metadata.
  imageLabel: string
  overrides: Record<OverrideSlot, string>
}

// readVmEdges reads the image and asset override edges of the VM at
// objectKey. A missing edge reads as "".
async function readVmEdges(
  world: IWorldState,
  objectKey: string,
  signal?: AbortSignal,
): Promise<VmEdges> {
  // Look up the first object of each edge predicate.
  const subject = keyToIRI(objectKey)
  const lookup = async (predicate: string) => {
    const resp = await world.lookupGraphQuads(
      subject,
      predicate,
      undefined,
      undefined,
      1,
      signal,
    )
    const obj = resp.quads?.[0]?.obj
    return obj ? iriToKey(obj) : ''
  }
  const [imageKey, kernel, rootfs, bios, wasm] = await Promise.all([
    lookup(PRED_V86_IMAGE),
    lookup(overridePredicate.kernel),
    lookup(overridePredicate.rootfs),
    lookup(overridePredicate.bios),
    lookup(overridePredicate.wasm),
  ])
  const image = imageKey
    ? await readV86Image(world, imageKey, signal)
    : undefined
  return {
    imageKey,
    imageLabel: image ? formatV86ImageLabel(image.image) : '',
    overrides: { kernel, rootfs, bios, wasm },
  }
}

// requestVmState asks the VM at objectKey for a target state. A start first
// approves the VM's process binding, which has the Space run the VM. The
// approval outlasts a stop, so the runner commits it. A start needs contents
// to approve the binding.
async function requestVmState(
  world: IWorldState,
  contents: SpaceContents | null | undefined,
  objectKey: string,
  target: VmState,
): Promise<void> {
  if (target === VmState.VmState_RUNNING) {
    await contents?.setProcessBinding(objectKey, VmV86TypeID, true)
  }
  const op = SetV86StateOp.create({ objectKey, state: target })
  await world.applyWorldOp(SetV86StateOpTypeID, SetV86StateOp.toBinary(op), '')
}

// writeOverride moves the override edge of one slot from prevKey to nextKey,
// where "" means no override.
async function writeOverride(
  world: IWorldState,
  objectKey: string,
  slot: OverrideSlot,
  prevKey: string,
  nextKey: string,
): Promise<void> {
  const subject = keyToIRI(objectKey)
  const predicate = overridePredicate[slot]
  if (prevKey) {
    await world.deleteGraphQuad(subject, predicate, keyToIRI(prevKey))
  }
  if (nextKey) {
    await world.setGraphQuad(subject, predicate, keyToIRI(nextKey))
  }
}

// useVmV86 watches the VM at objectKey and reads what it boots from, with
// defaults for every field not yet loaded.
function useVmV86(
  worldState: ObjectViewerComponentProps['worldState'],
  objectKey: string,
) {
  // Watch the VM.
  const vmResource = useStreamingResource(
    worldState,
    useCallback(
      (world: IWorldState, signal: AbortSignal) =>
        watchVmObject(world, objectKey, (b) => VmV86.fromBinary(b), signal),
      [objectKey],
    ),
    [],
  )

  // Watch its edges, and read the UnixFS objects an override may reference.
  const edgesResource = useWorldQuery(
    worldState,
    (world, signal) => readVmEdges(world, objectKey, signal),
    [objectKey],
  )
  const unixfsResource = useResource(
    worldState,
    (world: IWorldState, signal: AbortSignal) =>
      listObjectsWithType(world, FSNodeTypeID, signal),
    [],
  )

  // Default every field that has not loaded yet.
  const vm = vmResource.value ?? VmV86.create()
  useObjectName(vm.name)

  // Hold the view while the edges for this VM first load, so no default
  // image stands in for them. A reconnect keeps the edges it had, and a
  // failed read keeps them under its notice.
  const edges = resourceContent(edgesResource)
  return {
    loaded: !!vmResource.value && (edges !== null || !edgesResource.loading),
    edgesError: edgesResource.error,
    edgesRetry: edgesResource.retry,
    loadError: vmResource.error,
    name: vm.name || objectKey,
    state: vm.observedState ?? VmState.VmState_STOPPED,
    desired: vm.state ?? VmState.VmState_STOPPED,
    errorMessage: vm.errorMessage?.trim() ?? '',
    memoryMb: vm.config?.memoryMb ?? 0,
    mounts: vm.config?.mounts ?? [],
    imageKey: edges?.imageKey ?? '',
    imageLabel: edges?.imageLabel ?? '',
    overrides: edges?.overrides ?? null,
    unixfsKeys: unixfsResource.value ?? [],
  }
}

// VmV86Viewer displays a V86 virtual machine. A stopped or failed VM shows
// its machine card with Start or Reset. A running VM shows its screen and
// serial console.
export default function VmV86Viewer({
  objectInfo,
  worldState,
  spaceContents,
}: ObjectViewerComponentProps) {
  // Follow the VM, its Space contents and the request it is sending.
  const objectKey = getObjectKey(objectInfo)
  const contextContentsResource = SpaceContentsContext.useContext()
  const contents = useResourceValue(spaceContents ?? contextContentsResource)
  const world = worldState.value
  const { edgesError, edgesRetry, ...vm } = useVmV86(worldState, objectKey)
  const [operationError, request] = useVmRequest()

  // setVmState requests a target state from the view.
  const setVmState = (target: VmState) => {
    if (!world) return
    request(() => requestVmState(world, contents, objectKey, target))
  }

  // Hold the view until the VM record loads, so no default record stands
  // in for it.
  if (!vm.loaded) {
    return (
      <div className="bg-background-primary h-full w-full">
        {vm.loadError ? (
          <ViewerStatus
            state="failed"
            message={`Could not read the virtual machine: ${vm.loadError.message}`}
          />
        ) : (
          <ViewerStatus state="waiting" what="the virtual machine" />
        )}
      </div>
    )
  }

  // A VM shows its screen from start until it stops or fails.
  const running =
    vm.state !== VmState.VmState_ERROR &&
    (vm.desired === VmState.VmState_RUNNING ||
      vm.state !== VmState.VmState_STOPPED)
  return (
    <div className="bg-background-primary flex h-full w-full flex-col overflow-hidden">
      {running ? (
        <VmRunningView
          objectKey={objectKey}
          state={vm.state}
          stopRequested={vm.desired === VmState.VmState_STOPPED}
          onStop={() => setVmState(VmState.VmState_STOPPED)}
          operationError={operationError}
        />
      ) : (
        <>
          <VmHeader state={vm.state} />
          {edgesError && (
            <ViewerStatus
              state="failed"
              message={`Could not read the virtual machine's images: ${edgesError.message}`}
              retry={edgesRetry}
            />
          )}
          <VmMachineCard
            {...vm}
            operationError={operationError}
            startDisabled={!world || !contents}
            onStart={() => setVmState(VmState.VmState_RUNNING)}
            onReset={() => setVmState(VmState.VmState_STOPPED)}
            onOverrideChange={(slot, prevKey, nextKey) =>
              world &&
              request(() =>
                writeOverride(world, objectKey, slot, prevKey, nextKey),
              )
            }
          />
        </>
      )}
    </div>
  )
}
