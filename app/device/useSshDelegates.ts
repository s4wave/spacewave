import { useMemo } from 'react'

import {
  useResource,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import { resourceContent } from '@aptre/bldr-sdk/hooks/index.js'
import { DeviceHandle } from '@s4wave/sdk/device/device.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'

import {
  isSelectableSshDelegate,
  type SshDelegateCandidate,
} from './ssh-route.js'

const emptyDelegates: SshDelegateCandidate[] = []

// readOneAvailability reads the initial availability snapshot from a Device
// handle and releases the handle immediately.
async function readOneAvailability(
  world: IWorldState,
  objectKey: string,
  signal: AbortSignal,
): Promise<SshDelegateCandidate | null> {
  let handle: DeviceHandle | undefined
  try {
    const access = await world.accessTypedObject(objectKey, signal)
    const ref = world.getResourceRef().createRef(access.resourceId)
    if (access.typeId !== DeviceTypeID) {
      ref.release()
      return null
    }
    handle = new DeviceHandle(ref)
    for await (const availability of handle.watchDeviceAvailability(signal)) {
      if (
        isSelectableSshDelegate(availability) &&
        availability.device?.peerId
      ) {
        return {
          deviceObjectKey: objectKey,
          devicePeerId: availability.device.peerId,
          deviceLabel: availability.device.label || objectKey,
        }
      }
      return null
    }
  } catch {
    return null
  } finally {
    handle?.release()
  }
  return null
}

// useSshDelegates discovers online managed Devices in the current Space whose
// capabilities advertise an available ssh-client node.
export function useSshDelegates(
  spaceWorldResource: Resource<IWorldState | null> | undefined,
): SshDelegateCandidate[] {
  const keysResource = useWorldQuery(
    spaceWorldResource ?? {
      value: null,
      loading: false,
      error: null,
      retry: () => {},
    },
    async (world, signal) => {
      if (typeof world.listObjectsWithType !== 'function') return []
      return await world.listObjectsWithType(DeviceTypeID, signal)
    },
    [],
  )
  const deviceKeys = resourceContent(keysResource)
  const world = spaceWorldResource?.value ?? null

  const delegatesResource = useResource(
    async (signal) => {
      if (!world || !deviceKeys?.length) return emptyDelegates
      const results = await Promise.all(
        deviceKeys.map((key) => readOneAvailability(world, key, signal)),
      )
      return results.filter(
        (candidate): candidate is SshDelegateCandidate => candidate !== null,
      )
    },
    [world, deviceKeys],
  )

  return useMemo(
    () => delegatesResource.value ?? emptyDelegates,
    [delegatesResource.value],
  )
}
