type State = {
  phase: string
  hasCheckpoint: boolean
  humanInput: boolean
  hasCrashArtifacts: boolean
}

export const title =
  'Sandbox ObjectViewer screen: dormant card, live FrameView, takeover, snapshots, and crash logs'

const labels: Record<string, string> = {
  dormant: 'Dormant card (Boot / Restore)',
  waiting_device: 'Waiting for capable Device',
  booting: 'Booting sandbox',
  running_watch: 'Running (watching live screen)',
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
    ClickTakeControl: 'click Take Control',
    ClickReleaseControl: 'press Esc / Release',
    ClickSnapshot: 'click Snapshot',
    SnapshotDone: 'checkpoint saved',
    ClickStop: 'click Stop',
    ClickRestoreMatch: 'click Restore (matching ABI)',
    ClickRestoreMismatch: 'click Restore (ABI differs)',
    ClickColdBootDisk: 'opt in: cold-boot disk only',
  })[action] ?? null
