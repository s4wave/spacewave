import {
  DeviceAvailabilityState,
  DeviceCapabilityState,
  type Device,
  type DeviceAvailability,
  type DeviceCapability,
} from '@s4wave/sdk/device/device.pb.js'

export const DeviceCapabilityKindSshClient = 'ssh-client'

export interface SshDelegateCandidate {
  deviceObjectKey: string
  devicePeerId: string
  deviceLabel: string
}

export type SshRoute =
  | { kind: 'direct' }
  | {
      kind: 'delegated'
      deviceObjectKey: string
      devicePeerId: string
      deviceLabel: string
    }
  | { kind: 'none'; reason: string }

export const NO_SSH_ROUTE_REASON =
  'SSH terminals need the Spacewave desktop app or an online Device with SSH delegation enabled.'

// findSshDelegateCapability returns the selectable ssh-client capability on
// a Device, if local policy and Space grants both permit it.
export function findSshDelegateCapability(
  device: Device | undefined,
): DeviceCapability | undefined {
  if (!device?.peerId) return undefined
  return device.capabilities?.find(
    (cap) =>
      cap.kind === DeviceCapabilityKindSshClient &&
      (cap.state === DeviceCapabilityState.AVAILABLE ||
        cap.state === DeviceCapabilityState.ACTIVE),
  )
}

// isSelectableSshDelegate returns true when the Device is online and advertises
// a usable ssh-client capability.
export function isSelectableSshDelegate(
  availability: DeviceAvailability | undefined,
): boolean {
  if (!availability?.device) return false
  if (availability.state !== DeviceAvailabilityState.ONLINE) return false
  return !!findSshDelegateCapability(availability.device)
}

// resolveSshRoute determines how an SSH Host terminal can connect from the
// current runtime before any Terminal object is created.
export function resolveSshRoute(
  desktop: boolean,
  delegates: readonly SshDelegateCandidate[],
  preferredDeviceKey?: string,
): SshRoute {
  if (preferredDeviceKey) {
    const chosen = delegates.find(
      (candidate) => candidate.deviceObjectKey === preferredDeviceKey,
    )
    if (chosen) {
      return { kind: 'delegated', ...chosen }
    }
  }
  if (desktop) {
    return { kind: 'direct' }
  }
  const fallback = delegates[0]
  if (fallback) {
    return { kind: 'delegated', ...fallback }
  }
  return { kind: 'none', reason: NO_SSH_ROUTE_REASON }
}
