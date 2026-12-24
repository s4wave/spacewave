import {
  useCallback,
  useEffect,
  useMemo,
  useReducer,
  useRef,
  useState,
  type ReactNode,
} from 'react'

import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import {
  IsolationFloor,
  MountKind,
  NetworkMode,
} from '@go/github.com/s4wave/spacewave/forge/sandbox/sandbox.pb.js'
import { SandboxCheckpoint } from '@go/github.com/s4wave/spacewave/forge/sandbox/checkpoint/checkpoint.pb.js'
import type { Input } from '@s4wave/core/frametrack/frametrack.pb.js'
import { DeviceHandle } from '@s4wave/sdk/device/device.js'
import { DeviceTypeID } from '@s4wave/sdk/device/device_typeid.pb.js'
import { DisplayHandle, DisplayTypeID } from '@s4wave/sdk/display/display.js'
import {
  Sandbox,
  SandboxLifecycleState,
  SetSandboxStateOp,
} from '@s4wave/sdk/sandbox/sandbox.pb.js'
import {
  SandboxHandle,
  SandboxTypeID,
  SetSandboxStateOpTypeID,
} from '@s4wave/sdk/sandbox/sandbox.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import { LuBox } from 'react-icons/lu'
import {
  getObjectKey,
  type ObjectViewerComponentProps,
} from '@s4wave/web/object/object.js'
import { useObjectName } from '@s4wave/web/object/object-viewer-context.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import {
  ViewerStatus,
  type ViewerStatusProps,
} from '@s4wave/web/object/ViewerStatus.js'

import type { FrameSource } from '../frame/play-frames.js'
import { useShellTabsIfPresent, useTabId } from '../shell-tab-context.js'
import {
  TerminalPane,
  type TerminalPaneConnector,
} from '../terminal/TerminalPane.js'
import { SandboxViewerBody } from './SandboxViewerBody.js'
import {
  createInitialSandboxViewerState,
  sandboxViewerReducer,
  type SandboxActionError,
  type SandboxCheckpointInfo,
  type SandboxFixtureMetadata,
  type SandboxViewerActionId,
  type SandboxViewerPhase,
  type SandboxWorkspaceTab,
} from './state.js'

interface WatchedSandboxSnapshot {
  deleted: boolean
  revision: bigint
  sandbox: Sandbox | null
}

async function* watchSandboxObject(
  world: IWorldState,
  objectKey: string,
  signal: AbortSignal,
): AsyncIterable<WatchedSandboxSnapshot> {
  if (!objectKey) return
  const objectState = await world.getObject(objectKey, signal)
  if (!objectState) {
    yield { deleted: true, revision: 0n, sandbox: null }
    return
  }
  using object = objectState
  let revision = (await object.getRootRef(signal)).rev ?? 0n
  for (;;) {
    using cursor = await object.accessWorldState(undefined, signal)
    const blockResp = await cursor.getBlock({}, signal)
    if (!blockResp.found || !blockResp.data) {
      yield { deleted: true, revision, sandbox: null }
      return
    }
    yield {
      deleted: false,
      revision,
      sandbox: Sandbox.fromBinary(blockResp.data),
    }
    const next = await object.waitRev(revision + 1n, false, signal)
    if (!next.rev || next.rev === revision) {
      yield { deleted: true, revision, sandbox: null }
      return
    }
    revision = next.rev
  }
}

// readCheckpoint reads one SandboxCheckpoint object's info, or null when the
// object is gone or empty.
async function readCheckpoint(
  world: IWorldState,
  key: string,
  signal: AbortSignal,
): Promise<[string, SandboxCheckpointInfo] | null> {
  const objectState = await world.getObject(key, signal).catch(() => null)
  if (!objectState) return null
  using object = objectState
  using cursor = await object.accessWorldState(undefined, signal)
  const blockResp = await cursor.getBlock({}, signal)
  if (!blockResp.found || !blockResp.data) return null
  const cp = SandboxCheckpoint.fromBinary(blockResp.data)
  return [
    key,
    {
      label: cp.label ?? '',
      createdAt: cp.createdAt,
      crash: cp.crashCheckpoint ?? false,
    },
  ]
}

// readCheckpoints reads every SandboxCheckpoint named in keys at once, one
// object read each, and yields their info by key. A checkpoint is immutable
// once written, so the list is read again only when its keys change; a key
// that does not read is left out and its row keeps its place-in-list name.
async function* readCheckpoints(
  world: IWorldState,
  keys: string[],
  signal: AbortSignal,
): AsyncIterable<Record<string, SandboxCheckpointInfo>> {
  const read = await Promise.all(
    keys.map((key) => readCheckpoint(world, key, signal)),
  )
  yield Object.fromEntries(read.filter((e) => e !== null))
}

const watchDeviceState = (h: DeviceHandle, signal: AbortSignal) =>
  h.watchDeviceState(signal)

// useSandboxNames reads what a person calls the sandbox's Device and
// checkpoints: the Device's own label, watched so a rename shows as it
// lands, and each checkpoint's label, time and crash mark.
function useSandboxNames(
  worldState: ObjectViewerComponentProps['worldState'],
  deviceKey: string,
  checkpointKeys: string[],
): {
  deviceLabel: string
  checkpoints: Record<string, SandboxCheckpointInfo>
} {
  const deviceHandle = useAccessTypedHandle(
    worldState,
    deviceKey || null,
    DeviceHandle,
    DeviceTypeID,
  )
  const device = useStreamingResource(deviceHandle, watchDeviceState, []).value
  const keysId = checkpointKeys.join('\n')
  const factory = useCallback(
    (world: IWorldState, signal: AbortSignal) =>
      readCheckpoints(world, keysId.split('\n').filter(Boolean), signal),
    [keysId],
  )
  const checkpoints = useStreamingResource(worldState, factory, [keysId]).value
  return {
    deviceLabel: device?.label ?? '',
    checkpoints: checkpoints ?? emptyCheckpoints,
  }
}

const emptyCheckpoints: Record<string, SandboxCheckpointInfo> = {}

// emptyMetadata stands in until the sandbox is read.
const emptyMetadata: SandboxFixtureMetadata = {
  name: '',
  backendId: 'auto',
  isolationFloor: 'Default',
  networkMode: 'None (offline)',
  deviceLabel: '',
  milliCpu: 0,
  memoryBytes: 0,
  gpuCards: 0,
  mounts: [],
  checkpoints: {},
  errorMessage: '',
  crashLogText: '',
  lastFrameLabel: '',
  terminalLines: [],
}

// hasDisplay reports whether the sandbox has a screen: its spec asks for a
// graphical display, which the reconciler attaches, or one is linked.
function hasDisplay(sandbox: Sandbox): boolean {
  return (
    Boolean(sandbox.spec?.capabilities?.guiWayland) ||
    Boolean(sandbox.displayObjectKey)
  )
}

function lifecycleToPhase(
  observed: SandboxLifecycleState | undefined,
  desired: SandboxLifecycleState | undefined,
): SandboxViewerPhase {
  const effective =
    observed !== undefined && observed !== SandboxLifecycleState.UNKNOWN
      ? observed
      : desired
  switch (effective) {
    case SandboxLifecycleState.WAITING_CAPACITY:
      return 'waiting_device'
    case SandboxLifecycleState.BOOTING:
    case SandboxLifecycleState.RESTORING:
      return 'booting'
    case SandboxLifecycleState.RUNNING:
      return 'running_watch'
    case SandboxLifecycleState.SNAPSHOTTING:
      return 'snapshotting'
    case SandboxLifecycleState.ABI_MISMATCH:
      return 'abi_mismatch'
    case SandboxLifecycleState.FAILED:
      return 'failed'
    default:
      return 'dormant'
  }
}

function formatIsolationFloor(floor: IsolationFloor | undefined): string {
  switch (floor) {
    case IsolationFloor.PROCESS_BWRAP:
      return 'Process'
    case IsolationFloor.LINUX_NAMESPACE:
      return 'Container'
    case IsolationFloor.NATIVE_KVM:
      return 'Virtual machine'
    case IsolationFloor.WASM_VM:
      return 'WebAssembly'
    default:
      return 'Default'
  }
}

function formatNetworkMode(mode: NetworkMode | undefined): string {
  switch (mode) {
    case NetworkMode.SPACE_ONLY:
      return 'Space only'
    case NetworkMode.ALLOWLIST:
      return 'Allowlist'
    default:
      return 'None (offline)'
  }
}

function formatMountKind(kind: MountKind | undefined): string {
  switch (kind) {
    case MountKind.UNIXFS:
      return 'unixfs'
    case MountKind.GIT_DIR:
      return 'git'
    case MountKind.TMPFS:
      return 'tmpfs'
    case MountKind.CACHE:
      return 'cache'
    default:
      return 'host-bind'
  }
}

function resolveBackendLabel(sandbox: Sandbox): string {
  if (sandbox.backendId) return sandbox.backendId
  switch (sandbox.spec?.backend?.case) {
    case 'bwrap':
      return 'bwrap'
    case 's4fsNs':
      return 's4fs-ns'
    case 'docker':
      return 'docker'
    case 'kvmQemu':
      return 'kvm-qemu'
    case 'wasmVm':
      return 'wasm-vm'
    default:
      return 'auto'
  }
}

function sandboxToMetadata(sandbox: Sandbox): SandboxFixtureMetadata {
  const spec = sandbox.spec
  const backendId = resolveBackendLabel(sandbox)
  const engine =
    spec?.backend?.case === 'wasmVm' ? spec.backend.value.engine : undefined
  return {
    name: sandbox.name ?? '',
    backendId,
    engine,
    isolationFloor: formatIsolationFloor(spec?.isolationFloor),
    networkMode: formatNetworkMode(spec?.networkMode),
    deviceLabel: '',
    milliCpu: Number(spec?.milliCpu ?? 0n),
    memoryBytes: Number(spec?.memoryBytes ?? 0n),
    gpuCards: spec?.capabilities?.gpuCards?.count ?? 0,
    mounts: (spec?.mounts ?? []).map((m) => ({
      target: m.target ?? '',
      source: m.cache?.repoObjectKey || (m.source ?? ''),
      kind: formatMountKind(m.kind),
      readOnly: m.readOnly ?? false,
    })),
    checkpoints: {},
    errorMessage: sandbox.errorMessage ?? '',
    crashLogText: sandbox.lastCrashLogRef
      ? 'The sandbox saved its log when it stopped. This view cannot show it yet.'
      : '',
    lastFrameLabel: sandbox.lastDisplayThumbnailRef
      ? 'Saved when it stopped'
      : '',
    terminalLines: [],
  }
}

function emptyDisplayInput(signal: AbortSignal): AsyncIterable<Input> {
  return {
    [Symbol.asyncIterator](): AsyncIterator<Input> {
      return {
        next: () =>
          signal.aborted
            ? Promise.resolve({ done: true, value: undefined })
            : new Promise<IteratorResult<Input>>((resolve) => {
                signal.addEventListener(
                  'abort',
                  () => resolve({ done: true, value: undefined }),
                  { once: true },
                )
              }),
      }
    },
  }
}

// screenStatus is the Screen view's stage without a frame source: the display
// is not attached yet, or its handle failed; undefined while it is opened. A
// sandbox with no display has no Screen view at all.
function screenStatus(
  displayKey: string,
  displayHandle: { error?: Error | null; retry: () => void },
): ReactNode {
  if (!displayKey) return <ViewerStatus state="waiting" what="the screen" />
  if (!displayHandle.error) return undefined
  return (
    <ViewerStatus
      state="failed"
      message={`Could not open the screen: ${displayHandle.error.message}`}
      retry={displayHandle.retry}
    />
  )
}

// readStatus is the bar's stage until the sandbox arrives: why the read
// failed, or what is being read; null once a snapshot is available.
function readStatus(watched: {
  value: WatchedSandboxSnapshot | null
  loading: boolean
  error: Error | null
  retry: () => void
}): ViewerStatusProps | null {
  if (watched.error) {
    return {
      state: 'failed',
      message: `Could not read the sandbox: ${watched.error.message}`,
      retry: watched.retry,
    }
  }
  if (!watched.value && watched.loading) {
    return { state: 'waiting', what: 'the sandbox' }
  }
  return null
}

// SandboxTerminal is the Terminal tab's console. It is mounted only while the
// tab is active on a running sandbox, so the sandbox resource handle it opens
// lives exactly as long as the terminal is shown.
function SandboxTerminal({
  worldState,
  objectKey,
}: {
  worldState: ObjectViewerComponentProps['worldState']
  objectKey: string
}) {
  const sandboxHandle = useAccessTypedHandle(
    worldState,
    objectKey,
    SandboxHandle,
    SandboxTypeID,
  )
  const connectTerminal = useMemo<TerminalPaneConnector | undefined>(() => {
    const handle = sandboxHandle.value
    if (!handle) return undefined
    return (frames, signal) => handle.connectTerminal(frames, signal)
  }, [sandboxHandle.value])
  if (sandboxHandle.error) {
    return (
      <ViewerStatus
        state="failed"
        message={`Could not open the terminal: ${sandboxHandle.error.message}`}
        retry={sandboxHandle.retry}
      />
    )
  }
  return (
    <TerminalPane
      session="console"
      connectTerminal={connectTerminal}
      onRetry={sandboxHandle.retry}
    />
  )
}

/**
 * SandboxViewer is the Spacewave ObjectViewer for spacewave/sandbox World
 * objects across bwrap, s4fs-ns, docker, kvm-qemu, and wasm-vm backends.
 */
export function SandboxViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const [actionError, setActionError] = useState<
    (SandboxActionError & { retry: () => void }) | null
  >(null)
  const pendingLocalWritesRef = useRef(0)
  const [state, dispatch] = useReducer(
    sandboxViewerReducer,
    undefined,
    createInitialSandboxViewerState,
  )

  const streamFactory = useCallback(
    (world: IWorldState, signal: AbortSignal) =>
      watchSandboxObject(world, objectKey, signal),
    [objectKey],
  )
  const watched = useStreamingResource(worldState, streamFactory, [objectKey])

  const snapshot = watched.value
  const sandbox = snapshot?.sandbox ?? null
  useObjectName(sandbox?.name)

  // Synchronize watched World revisions into the viewer reducer so optimistic
  // local actions persist until a new revision lands and concurrent external
  // writers surface the changed-elsewhere banner.
  useEffect(() => {
    if (!snapshot) return
    if (snapshot.deleted) {
      pendingLocalWritesRef.current = 0
      dispatch({ type: 'object_deleted' })
      return
    }
    const current = snapshot.sandbox
    if (!current) return
    const isLocalWrite = pendingLocalWritesRef.current > 0
    if (isLocalWrite) {
      pendingLocalWritesRef.current -= 1
    }
    const checkpointKeys = current.checkpointKeys ?? []
    const activeCheckpointKey = current.activeCheckpointKey ?? ''
    dispatch({
      type: 'world_sync',
      revision: snapshot.revision,
      externalWriter: !isLocalWrite,
      payload: {
        phase: lifecycleToPhase(current.observedState, current.desiredState),
        hasDisplay: hasDisplay(current),
        hasCheckpoint:
          activeCheckpointKey.length > 0 || checkpointKeys.length > 0,
        hasCrashArtifacts:
          Boolean(current.lastCrashLogRef) ||
          Boolean(current.lastDisplayThumbnailRef) ||
          current.observedState === SandboxLifecycleState.FAILED,
        activeCheckpointKey,
        checkpointKeys,
        errorMessage: current.errorMessage ?? '',
        backendId: resolveBackendLabel(current),
        deviceKey: current.deviceKey ?? '',
      },
    })
  }, [snapshot])

  // Open the live spacewave/display handle whenever the sandbox advertises one.
  const displayHandle = useAccessTypedHandle(
    worldState,
    sandbox?.displayObjectKey || null,
    DisplayHandle,
    DisplayTypeID,
  )
  // The terminal, and its sandbox resource handle, exist only while the
  // Terminal tab is active on a running sandbox.
  const terminalActive =
    state.activeTab === 'terminal' &&
    (state.phase === 'running_watch' || state.phase === 'running_control')
  const frameSource = useMemo<FrameSource | undefined>(() => {
    const handle = displayHandle.value
    if (!handle) return undefined
    if (state.humanInput) {
      return {
        kind: 'control',
        open: (input, signal) => handle.connectDisplay(input, signal),
      }
    }
    return {
      kind: 'view',
      open: (signal) =>
        handle.connectDisplay(emptyDisplayInput(signal), signal),
    }
  }, [displayHandle.value, state.humanInput])

  const { deviceLabel, checkpoints } = useSandboxNames(
    worldState,
    state.deviceKey,
    state.checkpointKeys,
  )
  const metadata = useMemo<SandboxFixtureMetadata>(
    () =>
      sandbox
        ? { ...sandboxToMetadata(sandbox), deviceLabel, checkpoints }
        : emptyMetadata,
    [sandbox, deviceLabel, checkpoints],
  )

  // applyDesiredState writes the press's desired state. A failed write keeps
  // the press and a retry of the same write for its notice.
  const applyDesiredState = useCallback(
    function apply(
      action: SandboxViewerActionId,
      desiredState: SandboxLifecycleState,
      checkpointKey = '',
      diskOnlyColdBoot = false,
    ) {
      const world = worldState.value
      if (!world || !objectKey) return
      setActionError(null)
      pendingLocalWritesRef.current += 1
      const op = SetSandboxStateOp.create({
        objectKey,
        desiredState,
        checkpointKey,
        diskOnlyColdBoot,
        timestamp: new Date(),
      })
      void world
        .applyWorldOp(
          SetSandboxStateOpTypeID,
          SetSandboxStateOp.toBinary(op),
          '',
        )
        .catch((err: unknown) => {
          pendingLocalWritesRef.current = Math.max(
            0,
            pendingLocalWritesRef.current - 1,
          )
          setActionError({
            action,
            message: err instanceof Error ? err.message : String(err),
            retry: () =>
              apply(action, desiredState, checkpointKey, diskOnlyColdBoot),
          })
        })
    },
    [worldState, objectKey],
  )

  // handleAction runs a press. Restore resumes checkpointKey, or the active
  // checkpoint when the bar's Restore was pressed.
  const handleAction = useCallback(
    (action: SandboxViewerActionId, checkpointKey?: string) => {
      switch (action) {
        case 'boot':
          dispatch({ type: 'click_boot' })
          applyDesiredState(action, SandboxLifecycleState.BOOTING)
          break
        case 'restore': {
          const key = checkpointKey || state.activeCheckpointKey
          if (!state.checkpointKeys.includes(key)) break
          dispatch({ type: 'click_restore', checkpointKey: key })
          applyDesiredState(action, SandboxLifecycleState.RESTORING, key)
          break
        }
        case 'cancel':
          dispatch({ type: 'click_cancel' })
          applyDesiredState(action, SandboxLifecycleState.DORMANT)
          break
        case 'stop':
          dispatch({ type: 'click_stop' })
          applyDesiredState(action, SandboxLifecycleState.DORMANT)
          break
        case 'take_control':
          dispatch({ type: 'click_take_control' })
          break
        case 'release_control':
          dispatch({ type: 'click_release_control' })
          break
        case 'snapshot':
          dispatch({ type: 'click_snapshot' })
          applyDesiredState(action, SandboxLifecycleState.SNAPSHOTTING)
          break
        case 'cold_boot_disk':
          dispatch({ type: 'click_cold_boot_disk' })
          applyDesiredState(
            action,
            SandboxLifecycleState.BOOTING,
            state.activeCheckpointKey,
            true,
          )
          break
      }
    },
    [applyDesiredState, state.activeCheckpointKey, state.checkpointKeys],
  )

  // A UnixFS mount opens in the Space's own file viewer.
  const container = SpaceContainerContext.useContextSafe()
  const navigateToObjects = container?.navigateToObjects
  const handleOpenMount = useMemo(
    () =>
      navigateToObjects
        ? (source: string) => navigateToObjects([source])
        : undefined,
    [navigateToObjects],
  )

  const handleSelectTab = useCallback((tab: SandboxWorkspaceTab) => {
    dispatch({ type: 'select_tab', tab })
  }, [])

  const handleDismissChangedElsewhere = useCallback(() => {
    dispatch({ type: 'dismiss_changed_elsewhere' })
  }, [])

  // A deleted sandbox offers Close when the viewer is in a shell tab.
  const tabId = useTabId()
  const closeShellTab = useShellTabsIfPresent()?.closeShellTab
  const handleClose = useMemo(
    () => (tabId && closeShellTab ? () => closeShellTab(tabId) : undefined),
    [tabId, closeShellTab],
  )

  // Until the sandbox arrives, keep the bar over what is read or why the read
  // failed.
  const status = readStatus(watched)
  if (status) {
    return (
      <div className="bg-background-primary flex h-full w-full flex-col">
        <ViewerBar icon={<LuBox />} title="Sandbox" />
        <ViewerStatus {...status} />
      </div>
    )
  }

  const stageSlot = frameSource
    ? undefined
    : screenStatus(sandbox?.displayObjectKey ?? '', displayHandle)

  const terminalSlot = terminalActive ? (
    <SandboxTerminal worldState={worldState} objectKey={objectKey} />
  ) : undefined

  return (
    <SandboxViewerBody
      state={state}
      metadata={metadata}
      frameSource={frameSource}
      stageSlot={stageSlot}
      terminalSlot={terminalSlot}
      actionError={actionError ?? undefined}
      onAction={handleAction}
      onOpenMount={handleOpenMount}
      onSelectTab={handleSelectTab}
      onDismissChangedElsewhere={handleDismissChangedElsewhere}
      onDismissActionError={() => setActionError(null)}
      onRetryAction={actionError?.retry}
      onClose={handleClose}
    />
  )
}
