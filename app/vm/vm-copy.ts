import { VmState } from '@s4wave/sdk/vm/v86.pb.js'

// VmErrorKind names what failed: the VM's own run, or a change the owner
// asked for, such as Start, Stop, Reset or a new image.
export type VmErrorKind = 'runtime' | 'request'

// vmErrorLeads are the plain lead-ins that come before the error's own words.
const vmErrorLeads: Record<VmErrorKind, string> = {
  runtime: 'The virtual machine stopped with an error.',
  request: "Your change to the virtual machine didn't go through.",
}

// vmErrorLead returns the plain sentence that leads a VM error notice.
export function vmErrorLead(kind: VmErrorKind): string {
  return vmErrorLeads[kind]
}

// vmStateLabels are the plain words a VM state badge shows.
const vmStateLabels: Record<VmState, string> = {
  [VmState.VmState_STOPPED]: 'Stopped',
  [VmState.VmState_STARTING]: 'Starting',
  [VmState.VmState_RUNNING]: 'Running',
  [VmState.VmState_STOPPING]: 'Stopping',
  [VmState.VmState_ERROR]: 'Failed',
}

// vmStateLabel returns the plain word the badge shows for a VM state.
export function vmStateLabel(state: VmState): string {
  return vmStateLabels[state]
}
