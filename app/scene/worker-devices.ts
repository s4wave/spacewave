import { pushable } from 'it-pushable'

import {
  DeviceHandle,
  DeviceTypeID,
  findSelectableDeviceForgeWorker,
} from '@s4wave/sdk/device/device.js'
import type { Device } from '@s4wave/sdk/device/device.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

/** CardDevice is a listed Device as the Make a splat dialog offers it. */
export interface CardDevice {
  label: string
  // cards is the number of graphics cards its Forge Worker offers.
  cards: number
}

/** CardDevices is the read of every listed Device. */
export interface CardDevices {
  devices: Record<string, CardDevice>
  // reading is true while some listed Device has not been read once.
  reading: boolean
}

/** deviceCards counts the graphics cards the Device's Forge Worker offers. */
export function deviceCards(device: Device | null | undefined): number {
  const worker = findSelectableDeviceForgeWorker(device)
  return worker?.workerDeclaration?.cards?.length ?? 0
}

/**
 * watchCardDevices watches each Device in keys through its typed handle and
 * yields the whole read after each change. A Device that cannot be read
 * counts as one with no card, so it never holds the read in reading. Each
 * handle lives until signal aborts.
 */
export async function* watchCardDevices(
  world: IWorldState,
  keys: string[],
  signal: AbortSignal,
): AsyncGenerator<CardDevices> {
  // Each watch records its Device and wakes the loop below.
  const devices: Record<string, CardDevice> = {}
  const changed = pushable<true>({ objectMode: true })
  const end = () => changed.end()
  signal.addEventListener('abort', end, { once: true })
  const set = (key: string, device: CardDevice) => {
    devices[key] = device
    changed.push(true)
  }
  const watch = async (key: string) => {
    try {
      const access = await world.accessTypedObject(key, signal)
      if (!access.resourceId || access.typeId !== DeviceTypeID) {
        set(key, { label: key, cards: 0 })
        return
      }
      using handle = new DeviceHandle(
        world.getResourceRef().createRef(access.resourceId),
      )
      for await (const availability of handle.watchDeviceAvailability(signal)) {
        const device = availability.device
        set(key, { label: device?.label || key, cards: deviceCards(device) })
      }
    } catch {
      if (!signal.aborted) set(key, { label: key, cards: 0 })
    }
  }

  // Yield the read once now and again after every change.
  for (const key of keys) void watch(key)
  const snapshot = (): CardDevices => ({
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
