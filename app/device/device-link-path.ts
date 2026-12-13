import { DeviceLinkPathClass } from '@s4wave/sdk/device/device.pb.js'

// DeviceLinkPathTone selects the badge color for one link path class: direct
// for a radio-to-radio link, lan for shared Wi-Fi, away for the cloud path,
// and idle for no live link.
export type DeviceLinkPathTone = 'direct' | 'lan' | 'away' | 'idle'

// DeviceLinkPath is what the Devices view shows for one Device's best link.
export interface DeviceLinkPath {
  // label is the badge text.
  label: string
  // detail explains the path in the words a person sees on hover.
  detail: string
  // tone selects the badge color.
  tone: DeviceLinkPathTone
}

/**
 * describeDeviceLinkPath returns the badge for a Device's highest-ranked live
 * link path, or null when the observer cannot classify the link yet. A proto3
 * enum that arrives undefined counts as UNKNOWN.
 */
export function describeDeviceLinkPath(
  linkPath: DeviceLinkPathClass | undefined,
): DeviceLinkPath | null {
  switch (linkPath ?? DeviceLinkPathClass.UNKNOWN) {
    case DeviceLinkPathClass.DIRECT_NEARBY:
      return {
        label: 'Direct nearby',
        detail: 'Linked directly in the same room, with no router or cloud.',
        tone: 'direct',
      }
    case DeviceLinkPathClass.LAN:
      return {
        label: 'Local network',
        detail: 'Linked directly over the shared local network.',
        tone: 'lan',
      }
    case DeviceLinkPathClass.CLOUD:
      return {
        label: 'Cloud',
        detail: 'Linked through the internet or a cloud relay.',
        tone: 'away',
      }
    case DeviceLinkPathClass.OFFLINE:
      return {
        label: 'Offline',
        detail: 'No live link. Changes are saved locally and sync later.',
        tone: 'idle',
      }
    case DeviceLinkPathClass.UNKNOWN:
      return null
  }
}
