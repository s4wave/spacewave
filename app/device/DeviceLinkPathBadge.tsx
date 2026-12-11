import type { DeviceLinkPathClass } from '@s4wave/sdk/device/device.pb.js'
import { cn } from '@s4wave/web/style/utils.js'

import {
  describeDeviceLinkPath,
  type DeviceLinkPathTone,
} from './device-link-path.js'

const toneClass: Record<DeviceLinkPathTone, string> = {
  direct: 'border-emerald-400/20 bg-emerald-400/8 text-emerald-300',
  lan: 'border-brand/25 bg-brand/8 text-brand',
  away: 'border-amber-400/20 bg-amber-400/8 text-amber-300',
  idle: 'border-foreground/15 bg-foreground/5 text-foreground-alt/70',
}

export interface DeviceLinkPathBadgeProps {
  // linkPath is the Device's link path class from WatchDeviceAvailability.
  linkPath: DeviceLinkPathClass | undefined
  className?: string
}

/**
 * DeviceLinkPathBadge shows how this Session currently reaches a Device:
 * Direct nearby, LAN, Cloud, or Offline. It renders nothing while the class is
 * unknown, so the badge never claims a path the transport has not reported.
 */
export function DeviceLinkPathBadge({
  linkPath,
  className,
}: DeviceLinkPathBadgeProps) {
  const path = describeDeviceLinkPath(linkPath)
  if (!path) return null
  return (
    <span
      data-link-path={path.tone}
      title={path.detail}
      aria-label={`Link: ${path.label}`}
      className={cn(
        'micro-ten inline-flex items-center rounded-full border px-2 py-0.5 font-medium tracking-widest whitespace-nowrap uppercase select-none',
        toneClass[path.tone],
        className,
      )}
    >
      {path.label}
    </span>
  )
}
