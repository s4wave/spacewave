import {
  DeviceHandle,
  findSelectableDeviceForgeWorker,
  isDeviceSelectable,
} from '@s4wave/sdk/device/device.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

export interface BuildDeviceChoice {
  /** World object key passed to buildSpacePlugin. */
  key: string
  /** Human-readable device label, falling back to key when unavailable. */
  label: string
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

/** filterBuildDevices narrows devices by case-insensitive match on label or key. */
export function filterBuildDevices(
  devices: readonly BuildDeviceChoice[],
  query: string,
  limit = 100,
): { items: BuildDeviceChoice[]; hiddenCount: number } {
  const needle = query.trim().toLowerCase()
  const matched =
    needle === ''
      ? devices
      : devices.filter(
          (device) =>
            device.label.toLowerCase().includes(needle) ||
            device.key.toLowerCase().includes(needle),
        )
  if (matched.length <= limit) {
    return { items: [...matched], hiddenCount: 0 }
  }
  return {
    items: matched.slice(0, limit),
    hiddenCount: matched.length - limit,
  }
}
