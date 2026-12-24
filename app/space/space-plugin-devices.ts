import {
  DeviceHandle,
  findSelectableDeviceForgeWorker,
  isDeviceSelectable,
} from '@s4wave/sdk/device/device.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

import type { PluginChoice } from './plugin-choices.js'

export interface BuildDeviceChoice extends PluginChoice {
  /** True when the device is ready with a selectable forge-worker capability, or state could not be read. */
  buildCapable: boolean
}

/**
 * readBuildDeviceChoice reads one Device state snapshot to resolve its human
 * label and whether it advertises a selectable forge-worker capability.
 */
export async function readBuildDeviceChoice(
  world: IWorldState,
  objectKey: string,
  signal: AbortSignal,
): Promise<BuildDeviceChoice> {
  if (typeof world.accessTypedObject !== 'function') {
    return { key: objectKey, label: objectKey, buildCapable: true }
  }
  let handle: DeviceHandle | undefined
  try {
    const access = await world.accessTypedObject(objectKey, signal)
    const ref = world.getResourceRef().createRef(access.resourceId)
    if (access.typeId !== DeviceTypeID) {
      ref.release()
      return { key: objectKey, label: objectKey, buildCapable: false }
    }
    handle = new DeviceHandle(ref)
    for await (const device of handle.watchDeviceState(signal)) {
      const label = device?.label?.trim() || objectKey
      const buildCapable =
        isDeviceSelectable(device) &&
        findSelectableDeviceForgeWorker(device) != null
      return { key: objectKey, label, buildCapable }
    }
  } catch {
    return { key: objectKey, label: objectKey, buildCapable: true }
  } finally {
    handle?.release()
  }
  return { key: objectKey, label: objectKey, buildCapable: true }
}

function compareDevices(a: BuildDeviceChoice, b: BuildDeviceChoice): number {
  const labelDiff = a.label.localeCompare(b.label, undefined, {
    sensitivity: 'base',
  })
  if (labelDiff !== 0) return labelDiff
  return a.key.localeCompare(b.key, undefined, { sensitivity: 'base' })
}

export interface PartitionedBuildDevices {
  /** Ready devices with a forge-worker capability, sorted by label. */
  ready: BuildDeviceChoice[]
  /** Other registered devices hidden by default unless toggled on. */
  other: BuildDeviceChoice[]
}

/** partitionBuildDevices separates build-capable devices from other devices. */
export function partitionBuildDevices(
  devices: readonly BuildDeviceChoice[],
): PartitionedBuildDevices {
  const ready: BuildDeviceChoice[] = []
  const other: BuildDeviceChoice[] = []
  for (const device of devices) {
    if (device.buildCapable) {
      ready.push(device)
    } else {
      other.push(device)
    }
  }
  ready.sort(compareDevices)
  other.sort(compareDevices)
  return { ready, other }
}
