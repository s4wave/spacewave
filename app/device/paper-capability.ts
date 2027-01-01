import {
  DeviceCapabilityKindPaper,
  isDeviceCapabilitySelectable,
} from '@s4wave/sdk/device/device.js'
import type { DeviceCapability } from '@s4wave/sdk/device/device.pb.js'

/**
 * isBrowsablePaper reports whether the capability serves the printers and
 * scanners of its Device.
 */
export function isBrowsablePaper(capability?: DeviceCapability): boolean {
  return (
    capability?.kind === DeviceCapabilityKindPaper &&
    isDeviceCapabilitySelectable(capability)
  )
}
