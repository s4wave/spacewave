import { LuMonitorOff } from 'react-icons/lu'

import { useParams } from '@s4wave/web/router/router.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { SandboxViewerBody } from '@s4wave/app/sandbox/SandboxViewerBody.js'
import {
  createInitialSandboxViewerState,
  type SandboxFixtureMetadata,
  type SandboxViewerState,
} from '@s4wave/app/sandbox/state.js'

const noop = () => {}

const metadata: SandboxFixtureMetadata = {
  name: 'Spacewave OS Desktop VM',
  backendId: 'kvm-qemu',
  isolationFloor: 'Hardware KVM VM',
  networkMode: 'Space only',
  deviceName: 'devices/c4e5291db90568404a89b5b1ebf921cd',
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
  checkpointKeys: [
    'sandbox-checkpoint/cp-first-boot',
    'sandbox-checkpoint/cp-login',
  ],
  activeCheckpointKey: 'sandbox-checkpoint/cp-login',
  errorMessage: 'guest kernel panic',
  crashLogText:
    '[   12.401] Kernel panic - not syncing: VFS: Unable to mount root fs\n[   12.402] CPU: 0 PID: 1 Comm: swapper/0 Not tainted 6.8.0',
  lastFrameLabel: 'Last Wayland desktop frame (1280x800)',
  terminalLines: ['$ spacewave status', 'Space connected'],
}

const running = { phase: 'running_watch' } as const

interface Fixture {
  state: Partial<SandboxViewerState>
  noScreen?: boolean
  actionError?: string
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
  'no-screen': { state: running, noScreen: true },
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
    actionError: 'the Device refused the snapshot.',
  },
  deleted: { state: { ...running, deleted: true } },
}

// SandboxViewerDebug renders the sandbox viewer in one fixture state, with
// the viewport as its pane, for the viewer sweep. The route's state segment
// picks the fixture. An unknown or missing one shows the running screen.
export function SandboxViewerDebug() {
  const { state: name } = useParams()
  const fixture = fixtures[name ?? ''] ?? fixtures.screen
  const checkpointKeys = fixture.state.checkpointKeys ?? metadata.checkpointKeys
  const state = createInitialSandboxViewerState({
    checkpointKeys,
    activeCheckpointKey: checkpointKeys.at(-1) ?? '',
    backendId: metadata.backendId,
    deviceName: metadata.deviceName,
    ...fixture.state,
  })
  const stageSlot = fixture.noScreen ? (
    <ViewerStatus
      state="empty"
      icon={<LuMonitorOff />}
      message="This sandbox has no screen. Use the Terminal or Files view."
    />
  ) : undefined
  return (
    <div className="viewer-pane h-full w-full">
      <h1 className="sr-only">Sandbox viewer</h1>
      <SandboxViewerBody
        state={state}
        metadata={{
          ...metadata,
          checkpointKeys,
          activeCheckpointKey: state.activeCheckpointKey,
        }}
        stageSlot={stageSlot}
        actionError={fixture.actionError}
        onAction={noop}
        onSelectTab={noop}
        onDismissChangedElsewhere={noop}
        onDismissActionError={noop}
      />
    </div>
  )
}
