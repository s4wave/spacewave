import { useParams } from '@s4wave/web/router/router-context.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { SandboxViewerBody } from '@s4wave/app/sandbox/SandboxViewerBody.js'
import {
  createInitialSandboxViewerState,
  type SandboxActionError,
  type SandboxFixtureMetadata,
  type SandboxViewerState,
} from '@s4wave/app/sandbox/state.js'

const noop = () => {}

const metadata: SandboxFixtureMetadata = {
  name: 'Spacewave OS Desktop VM',
  backendId: 'kvm-qemu',
  isolationFloor: 'Virtual machine',
  networkMode: 'Space only',
  deviceLabel: 'Studio workstation',
  milliCpu: 6000,
  memoryBytes: 8 * 1024 * 1024 * 1024,
  gpuCards: 1,
  mounts: [
    {
      target: '/work',
      source: 'unixfs/repo-worktree',
      kind: 'unixfs',
      readOnly: false,
    },
    {
      target: '/src',
      source: 'vm/image/wasivm/default',
      kind: 'unixfs',
      readOnly: true,
    },
  ],
  checkpoints: {
    'sandbox-checkpoint/cp-first-boot': {
      label: 'Fresh install',
      createdAt: new Date('2026-12-09T18:20:00Z'),
      crash: false,
    },
    'sandbox-checkpoint/cp-crash': {
      label: '',
      createdAt: new Date('2026-12-10T22:47:00Z'),
      crash: true,
    },
    'sandbox-checkpoint/cp-login': {
      label: '',
      createdAt: new Date('2026-12-11T16:05:00Z'),
      crash: false,
    },
  },
  errorMessage: 'guest kernel panic',
  crashLogText:
    '[   12.401] Kernel panic - not syncing: VFS: Unable to mount root fs\n[   12.402] CPU: 0 PID: 1 Comm: swapper/0 Not tainted 6.8.0',
  lastFrameLabel: 'Saved when it stopped (1280 × 800)',
  terminalLines: ['$ spacewave status', 'Space connected'],
}

const checkpointKeys = Object.keys(metadata.checkpoints)
const deviceKey = 'devices/c4e5291db90568404a89b5b1ebf921cd'

const running = { phase: 'running_watch' } as const
const noDisplay = { ...running, hasDisplay: false } as const

interface Fixture {
  state: Partial<SandboxViewerState>
  // screenWaiting stands in for a display that is not attached yet.
  screenWaiting?: boolean
  // deviceUnread leaves the Device's label unread.
  deviceUnread?: boolean
  actionError?: SandboxActionError
}

// fixtures are the viewer states the sweep opens, by the route's state
// segment: one per phase, each running view, and each change another writer
// or a failed write makes while the viewer is open.
const fixtures: Record<string, Fixture> = {
  dormant: { state: { phase: 'dormant' } },
  fresh: { state: { phase: 'dormant', checkpointKeys: [] } },
  waiting: { state: { phase: 'waiting_device' } },
  booting: { state: { phase: 'booting' } },
  screen: { state: running },
  'screen-waiting': { state: running, screenWaiting: true },
  'no-display': { state: noDisplay },
  'no-display-files': { state: { ...noDisplay, activeTab: 'files' } },
  'booting-unnamed': { state: { phase: 'booting' }, deviceUnread: true },
  terminal: { state: { ...running, activeTab: 'terminal' } },
  files: { state: { ...running, activeTab: 'files' } },
  checkpoints: { state: { ...running, activeTab: 'checkpoints' } },
  control: { state: { phase: 'running_control' } },
  snapshotting: { state: { phase: 'snapshotting' } },
  abi: {
    state: {
      phase: 'abi_mismatch',
      errorMessage: 'checkpoint format 3 is older than backend format 4',
    },
  },
  failed: {
    state: { phase: 'failed', errorMessage: metadata.errorMessage },
  },
  changed: { state: { ...running, changedElsewhere: true } },
  'action-error': {
    state: running,
    actionError: {
      action: 'snapshot',
      message: 'the Device has no free disk space',
    },
  },
  deleted: { state: { ...running, deleted: true } },
}

// SandboxViewerDebug renders the sandbox viewer in one fixture state, with
// the viewport as its pane, for the viewer sweep. The route's state segment
// picks the fixture. An unknown or missing one shows the running screen.
export function SandboxViewerDebug() {
  const { state: name } = useParams()
  const fixture = fixtures[name ?? ''] ?? fixtures.screen
  const state = createInitialSandboxViewerState({
    checkpointKeys,
    activeCheckpointKey: checkpointKeys.at(-1) ?? '',
    backendId: metadata.backendId,
    deviceKey,
    ...fixture.state,
  })
  const stageSlot = fixture.screenWaiting ? (
    <ViewerStatus state="waiting" what="the screen" />
  ) : undefined
  return (
    <div className="viewer-pane h-full w-full">
      <h1 className="sr-only">Sandbox viewer</h1>
      <SandboxViewerBody
        state={state}
        metadata={
          fixture.deviceUnread ? { ...metadata, deviceLabel: '' } : metadata
        }
        stageSlot={stageSlot}
        actionError={fixture.actionError}
        onAction={noop}
        onOpenMount={noop}
        onSelectTab={noop}
        onDismissChangedElsewhere={noop}
        onDismissActionError={noop}
        onRetryAction={noop}
        onClose={noop}
      />
    </div>
  )
}
