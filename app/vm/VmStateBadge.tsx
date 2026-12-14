import { Badge } from '@s4wave/web/ui/badge.js'
import { VmState } from '@s4wave/sdk/vm/v86.pb.js'

import { vmStateLabel } from './vm-copy.js'

// stateVariant picks the badge treatment of each observed VM state.
const stateVariant: Record<
  VmState,
  'muted' | 'subtle' | 'success' | 'conflict'
> = {
  [VmState.VmState_STOPPED]: 'muted',
  [VmState.VmState_STARTING]: 'subtle',
  [VmState.VmState_RUNNING]: 'success',
  [VmState.VmState_STOPPING]: 'subtle',
  [VmState.VmState_ERROR]: 'conflict',
}

// VmStateBadge shows the observed state of a VM as a chip that never wraps or
// shrinks, so a narrow header gives way around it. A starting or stopping VM
// pulses its dot.
export function VmStateBadge({ state }: { state: VmState }) {
  const label = vmStateLabel(state)
  return (
    <Badge
      variant={stateVariant[state]}
      data-state={label}
      className="group shrink-0 whitespace-nowrap"
    >
      <span
        aria-hidden
        className="size-1.5 rounded-full bg-current group-data-[state=Starting]:animate-pulse group-data-[state=Stopping]:animate-pulse"
      />
      {label}
    </Badge>
  )
}
