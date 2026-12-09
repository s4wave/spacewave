type State = {
  phase: string
  policyAllowed: boolean
  isolationMet: boolean
  capacityReserved: boolean
  runtimeActive: boolean
  checkpointSaved: boolean
  checkpointAbiMatch: boolean
  cleanupConfirmed: boolean
}

export const title = 'Unified sandbox runtime: admission, boot, checkpoints, crashes, and fenced cleanup'

const labels: Record<string, string> = {
  submitted: 'Sandbox requested',
  waiting_capacity: 'Waiting for capable machine',
  booting: 'Capacity reserved and booting',
  running: 'Running (live screen and shell)',
  snapshotting: 'Saving checkpoint',
  stopping: 'Stopping and cleaning mounts',
  failed: 'Failed (logs and last frame kept)',
  stopped: 'Stopped (capacity released)',
  abi_mismatch: 'Restore blocked (ABI mismatch)',
}

export const state = (v: State) => labels[v.phase]

export const step = (action: string, from: State, _to: State) => {
  if (action === 'ReserveAndColdBoot') {
    return from.phase === 'waiting_capacity'
      ? 'machine free, reserve and boot'
      : 'reserve capacity and boot'
  }
  if (action === 'BootOrGuestCrash') {
    return from.phase === 'booting'
      ? 'boot timeout or panic'
      : 'guest crash'
  }
  return (
    {
      WaitForCapacity: 'no capable machine or busy',
      CancelWhileWaiting: 'cancel request',
      BootReady: 'guest ready, attach live view',
      StartSnapshot: 'capture checkpoint',
      FinishSnapshot: 'checkpoint saved',
      RequestStop: 'stop or cancel',
      ConfirmCleanup: 'cleanup confirmed, release capacity',
      RestoreMatchingCheckpoint: 'restore matching checkpoint',
      RestoreAbiMismatch: 'ABI differs, fail closed',
      ColdBootDiskOnly: 'opt in: cold-boot disk only',
      AbortMismatchRestore: 'abort restore',
    }[action] ?? null
  )
}
