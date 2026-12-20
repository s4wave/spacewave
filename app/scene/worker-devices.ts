import { pushable } from 'it-pushable'

import {
  DeviceHandle,
  findSelectableDeviceForgeWorker,
} from '@s4wave/sdk/device/device.js'
import type {
  Device,
  DeviceAvailability,
} from '@s4wave/sdk/device/device.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'

/** WorkerDevice is a listed Device as the Make a splat dialog offers it. */
export interface WorkerDevice {
  label: string
  // worker is whether the Device offers a selectable Forge Worker.
  worker: boolean
  // cards is the number of graphics cards its Forge Worker offers.
  cards: number
}

/** WorkerDevices is the read of every listed Device's Forge Worker. */
export type WorkerDevices = DeviceReads<WorkerDevice>

/** workerDevice reads the Device's Forge Worker and its graphics cards. */
export function workerDevice(
  key: string,
  device: Device | null | undefined,
): WorkerDevice {
  const worker = findSelectableDeviceForgeWorker(device)
  return {
    label: device?.label || key,
    worker: !!worker,
    cards: worker?.workerDeclaration?.cards?.length ?? 0,
  }
}

/**
 * watchWorkerDevices watches each Device in keys and yields the whole read
 * of their Forge Workers after each change. A Device that cannot be read
 * counts as one with no Worker. Each handle lives until signal aborts.
 */
export function watchWorkerDevices(
  world: IWorldState,
  keys: string[],
  signal: AbortSignal,
): AsyncGenerator<WorkerDevices> {
  return watchDevices(world, keys, signal, (key, availability) =>
    workerDevice(key, availability?.device),
  )
}

/** DeviceReads is the read of every listed Device, as read maps each. */
export interface DeviceReads<T> {
  devices: Record<string, T>
  // reading is true while some listed Device has not been read once.
  reading: boolean
}

/**
 * watchDevices watches each Device in keys through its typed handle and
 * yields the whole read after each change, mapping each availability through
 * read. A key that is not a Device, or one whose watch fails, reads as null,
 * so it never holds the read in reading. Each handle lives until signal
 * aborts. Cost: one typed object access and one availability stream per key.
 */
export async function* watchDevices<T>(
  world: IWorldState,
  keys: string[],
  signal: AbortSignal,
  read: (key: string, availability: DeviceAvailability | null) => T,
): AsyncGenerator<DeviceReads<T>> {
  // Each watch records its Device and wakes the loop below.
  const devices: Record<string, T> = {}
  const changed = pushable<true>({ objectMode: true })
  const end = () => changed.end()
  signal.addEventListener('abort', end, { once: true })
  const set = (key: string, availability: DeviceAvailability | null) => {
    devices[key] = read(key, availability)
    changed.push(true)
  }
  const watch = async (key: string) => {
    try {
      const access = await world.accessTypedObject(key, signal)
      if (!access.resourceId || access.typeId !== DeviceTypeID) {
        set(key, null)
        return
      }
      using handle = new DeviceHandle(
        world.getResourceRef().createRef(access.resourceId),
      )
      for await (const availability of handle.watchDeviceAvailability(signal)) {
        set(key, availability)
      }
    } catch {
      if (!signal.aborted) set(key, null)
    }
  }

  // Yield the read once now and again after every change.
  for (const key of keys) void watch(key)
  const snapshot = (): DeviceReads<T> => ({
    devices: { ...devices },
    reading: keys.some((key) => !(key in devices)),
  })
  try {
    yield snapshot()
    for await (const _ of changed) yield snapshot()
  } finally {
    signal.removeEventListener('abort', end)
    end()
  }
}
