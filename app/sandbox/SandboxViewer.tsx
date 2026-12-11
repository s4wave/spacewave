import {
  useCallback,
  useEffect,
  useMemo,
  useReducer,
  useRef,
  useState,
} from 'react'

import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import {
  IsolationFloor,
  MountKind,
  NetworkMode,
} from '@go/github.com/s4wave/spacewave/forge/sandbox/sandbox.pb.js'
import type { Input } from '@s4wave/core/frametrack/frametrack.pb.js'
import { DisplayHandle, DisplayTypeID } from '@s4wave/sdk/display/display.js'
import {
  Sandbox,
  SandboxLifecycleState,
  SetSandboxStateOp,
} from '@s4wave/sdk/sandbox/sandbox.pb.js'
import { SetSandboxStateOpTypeID } from '@s4wave/sdk/sandbox/sandbox_typeid.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import { LuBox, LuMonitorOff } from 'react-icons/lu'
import {
  getObjectKey,
  type ObjectViewerComponentProps,
} from '@s4wave/web/object/object.js'
import { useObjectName } from '@s4wave/web/object/ObjectViewerContext.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import {
  ViewerStatus,
  type ViewerStatusProps,
} from '@s4wave/web/object/ViewerStatus.js'

import type { FrameSource } from '../frame/play-frames.js'
import { SandboxViewerBody } from './SandboxViewerBody.js'
import {
  createInitialSandboxViewerState,
  sandboxViewerReducer,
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
      return 'Bubblewrap process'
    case IsolationFloor.LINUX_NAMESPACE:
      return 'Linux namespace (s4fs-ns)'
    case IsolationFloor.NATIVE_KVM:
      return 'Hardware KVM VM'
    case IsolationFloor.WASM_VM:
      return 'WebAssembly VM'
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
    case MountKind.TMPFS:
      return 'tmpfs'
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
    deviceName: sandbox.deviceName ?? '',
    milliCpu: Number(spec?.milliCpu ?? 0n),
    memoryBytes: Number(spec?.memoryBytes ?? 0n),
    gpuCards: spec?.capabilities?.gpuCards?.count ?? 0,
    mounts: (spec?.mounts ?? []).map((m) => ({
      target: m.target ?? '',
      source: m.source ?? '',
      kind: formatMountKind(m.kind),
      readOnly: m.readOnly ?? false,
    })),
    checkpointKeys: sandbox.checkpointKeys ?? [],
    activeCheckpointKey: sandbox.activeCheckpointKey ?? '',
    errorMessage: sandbox.errorMessage ?? '',
    crashLogText: sandbox.lastCrashLogRef
      ? 'Crash log block retained in Hydra.'
      : '',
    lastFrameLabel: sandbox.lastDisplayThumbnailRef
      ? 'Last display frame thumbnail retained in Hydra.'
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

/**
 * SandboxViewer is the Spacewave ObjectViewer for spacewave/sandbox World
 * objects across bwrap, s4fs-ns, docker, kvm-qemu, and wasm-vm backends.
 */
export function SandboxViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const [actionError, setActionError] = useState('')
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
        deviceName: current.deviceName ?? '',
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

  const metadata = useMemo<SandboxFixtureMetadata>(() => {
    if (!sandbox) {
      return {
        name: '',
        backendId: 'auto',
        isolationFloor: 'Default',
        networkMode: 'None (offline)',
        deviceName: '',
        milliCpu: 0,
        memoryBytes: 0,
        gpuCards: 0,
        mounts: [],
        checkpointKeys: [],
        activeCheckpointKey: '',
        errorMessage: '',
        crashLogText: '',
        lastFrameLabel: '',
        terminalLines: [],
      }
    }
    return sandboxToMetadata(sandbox)
  }, [sandbox])

  const applyDesiredState = useCallback(
    (
      desiredState: SandboxLifecycleState,
      checkpointKey = '',
      diskOnlyColdBoot = false,
    ) => {
      const world = worldState.value
      if (!world || !objectKey) return
      setActionError('')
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
          setActionError(err instanceof Error ? err.message : String(err))
        })
    },
    [worldState, objectKey],
  )

  const handleAction = useCallback(
    (action: SandboxViewerActionId) => {
      switch (action) {
        case 'boot':
          dispatch({ type: 'click_boot' })
          applyDesiredState(SandboxLifecycleState.BOOTING)
          break
        case 'restore':
          dispatch({ type: 'click_restore' })
          applyDesiredState(
            SandboxLifecycleState.RESTORING,
            state.activeCheckpointKey,
          )
          break
        case 'cancel':
          dispatch({ type: 'click_cancel' })
          applyDesiredState(SandboxLifecycleState.DORMANT)
          break
        case 'stop':
          dispatch({ type: 'click_stop' })
          applyDesiredState(SandboxLifecycleState.DORMANT)
          break
        case 'take_control':
          dispatch({ type: 'click_take_control' })
          break
        case 'release_control':
          dispatch({ type: 'click_release_control' })
          break
        case 'snapshot':
          dispatch({ type: 'click_snapshot' })
          applyDesiredState(SandboxLifecycleState.SNAPSHOTTING)
          break
        case 'cold_boot_disk':
          dispatch({ type: 'click_cold_boot_disk' })
          applyDesiredState(
            SandboxLifecycleState.BOOTING,
            state.activeCheckpointKey,
            true,
          )
          break
      }
    },
    [applyDesiredState, state.activeCheckpointKey],
  )

  const handleSelectTab = useCallback((tab: SandboxWorkspaceTab) => {
    dispatch({ type: 'select_tab', tab })
  }, [])

  const handleDismissChangedElsewhere = useCallback(() => {
    dispatch({ type: 'dismiss_changed_elsewhere' })
  }, [])

  // Until the sandbox arrives, keep the bar over what is read or why the read
  // failed.
  const readStatus: ViewerStatusProps | null = watched.error
    ? {
        state: 'failed',
        message: `Could not read the sandbox: ${watched.error.message}`,
        retry: watched.retry,
      }
    : !snapshot && watched.loading
      ? { state: 'waiting', what: 'the sandbox' }
      : null
  if (readStatus) {
    return (
      <div className="bg-background-primary flex h-full w-full flex-col">
        <ViewerBar icon={<LuBox />} title="Sandbox" />
        <ViewerStatus {...readStatus} />
      </div>
    )
  }

  // Without a frame source the Screen view says why: no display published,
  // the display's handle failed, or it is still being opened.
  const displayKey = sandbox?.displayObjectKey ?? ''
  const stageSlot = frameSource ? undefined : !displayKey ? (
    <ViewerStatus
      state="empty"
      icon={<LuMonitorOff />}
      message="This sandbox has no screen. Use the Terminal or Files view."
    />
  ) : displayHandle.error ? (
    <ViewerStatus
      state="failed"
      message={`Could not open the screen: ${displayHandle.error.message}`}
      retry={displayHandle.retry}
    />
  ) : undefined

  return (
    <SandboxViewerBody
      state={state}
      metadata={metadata}
      frameSource={frameSource}
      stageSlot={stageSlot}
      actionError={actionError}
      onAction={handleAction}
      onSelectTab={handleSelectTab}
      onDismissChangedElsewhere={handleDismissChangedElsewhere}
      onDismissActionError={() => setActionError('')}
    />
  )
}
