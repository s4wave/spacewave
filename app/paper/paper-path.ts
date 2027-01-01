import {
  type Identity,
  State,
} from '@go/github.com/s4wave/spacewave/paper/paper.pb.js'
import { DeviceAvailabilityState } from '@s4wave/sdk/device/device.pb.js'
import { findSelectableDevicePaper } from '@s4wave/sdk/device/device.js'
import type { Path } from '@s4wave/sdk/paper/paper.pb.js'
import type { ChipTone } from '@s4wave/web/ui/table/Table.js'

import { describeDeviceLinkPath } from '../device/device-link-path.js'

/** PaperChip is a state in a word or two. */
export interface PaperChip {
  label: string
  tone: ChipTone
}

/** PaperStatus is what printers and scanners both report. */
export interface PaperStatus {
  identity?: Identity
  state?: State
  detail?: string
}

/** PaperPath is one Device's way to a machine, as drawn. */
export interface PaperPath {
  key: string
  device: string
  // note is the link to the Device, or why the machine needs a person.
  note?: string
  chip: PaperChip
  // usable is set while the Device reaches the machine.
  usable: boolean
}

/** describePaperState names a machine's state. */
export function describePaperState(state: State | undefined): PaperChip {
  switch (state ?? State.UNKNOWN) {
    case State.IDLE:
      return { label: 'Ready', tone: 'success' }
    case State.BUSY:
      return { label: 'Busy', tone: 'info' }
    case State.STOPPED:
      return { label: 'Needs attention', tone: 'warning' }
    case State.UNREACHABLE:
      return { label: 'No answer', tone: 'error' }
    case State.UNKNOWN:
      return { label: 'Unknown', tone: 'neutral' }
  }
}

/** describePaperPath returns what a person sees of one path. */
export function describePaperPath(
  path: Path | undefined,
  status: PaperStatus | undefined,
): PaperPath {
  // Name the path by its Device.
  const availability = path?.device
  const base = {
    key: path?.connectionObjectKey ?? '',
    device: availability?.device?.label || 'Device',
  }

  // A machine that answered describes itself.
  if (status?.identity?.id) {
    return {
      ...base,
      note:
        status.detail ||
        describeDeviceLinkPath(availability?.linkPathClass)?.label,
      chip: describePaperState(status.state),
      usable: status.state !== State.UNREACHABLE,
    }
  }

  // Otherwise the Device is why there is no answer.
  const chip = (label: string, tone: ChipTone = 'neutral') => ({
    ...base,
    note: path?.error || undefined,
    chip: { label, tone },
    usable: false,
  })
  if (availability && !findSelectableDevicePaper(availability.device)) {
    return chip('Not shared')
  }
  if (availability?.state === DeviceAvailabilityState.OFFLINE) {
    return { ...chip('Offline'), note: undefined }
  }
  return path?.error ? chip('Failed', 'error') : chip('Connecting')
}
