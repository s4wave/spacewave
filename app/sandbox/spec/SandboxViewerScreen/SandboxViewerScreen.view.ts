type State = {
  phase: string
  hasDisplay: boolean
  onScreen: boolean
  checkpoints: number
  active: number
  humanInput: boolean
  hasCrashArtifacts: boolean
}

export const title =
  'Sandbox ObjectViewer screen: dormant card, live screen, takeover, checkpoints, and crash logs'

const labels: Record<string, string> = {
  dormant: 'Dormant card (Boot / Restore)',
  waiting_device: 'Waiting for capable Device',
  booting: 'Booting sandbox',
  running_watch: 'Running',
  running_control: 'Running (human controls input)',
  snapshotting: 'Saving checkpoint',
  abi_mismatch: 'Restore blocked (ABI mismatch)',
  failed: 'Failed (crash logs and last frame)',
}

export const state = (v: State) => labels[v.phase]

export const step = (action: string, _from: State, _to: State) =>
  ({
    ClickBootWait: 'click Boot (no free Device)',
    ClickBootDirect: 'click Boot',
    DeviceReadyBoot: 'Device free, booting',
    ClickCancel: 'click Cancel',
    GuestReady: 'live screen attached',
    GuestCrash: 'guest fails',
    ClickTakeControl: 'click Take control',
    ClickReleaseControl: 'press Esc / Release',
    ClickSnapshot: 'click Save checkpoint',
    SnapshotDone: 'checkpoint saved',
    ClickStop: 'click Stop',
    ClickRestoreMatch: 'click Restore on a checkpoint',
    ClickRestoreMismatch: 'Restore (checkpoint from another runtime)',
    ClickColdBootDisk: 'click Boot from disk',
  })[action] ?? null
