import type { DeviceCapability } from '@s4wave/sdk/device/device.pb.js'
import {
  DeviceCapabilityKindFilesystem,
  deviceCheckoutRootCanRead,
  isDeviceCapabilitySelectable,
} from '@s4wave/sdk/device/device.js'
import { FSNodeTypeID } from '@go/github.com/s4wave/spacewave/db/unixfs/block/fstree_typeid.pb.js'

/**
 * isBrowsableCheckoutRoot reports whether the capability references a readable
 * folder.
 */
export function isBrowsableCheckoutRoot(
  capability?: DeviceCapability,
): boolean {
  const link = capability?.link
  return (
    capability?.kind === DeviceCapabilityKindFilesystem &&
    isDeviceCapabilitySelectable(capability) &&
    deviceCheckoutRootCanRead(capability.checkoutRoot) &&
    (!!link?.protocolId || (link?.typeId === FSNodeTypeID && !!link.objectKey))
  )
}
