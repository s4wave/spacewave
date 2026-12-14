// Pure state machine for the spacewave/sandbox ObjectViewer, matching
// app/sandbox/spec/SandboxViewerScreen/SandboxViewerScreen.tla.

export type SandboxViewerPhase =
  | 'dormant'
  | 'waiting_device'
  | 'booting'
  | 'running_watch'
  | 'running_control'
  | 'snapshotting'
  | 'abi_mismatch'
  | 'failed'

export type SandboxViewerActionId =
  | 'boot'
  | 'restore'
  | 'cancel'
  | 'stop'
  | 'take_control'
  | 'release_control'
  | 'snapshot'
  | 'cold_boot_disk'

// SandboxActionError is a press whose change to the sandbox failed: which
// press, and the error the write returned.
export interface SandboxActionError {
  action: SandboxViewerActionId
  message: string
}

export type SandboxWorkspaceTab =
  | 'screen'
  | 'terminal'
  | 'files'
  | 'checkpoints'

interface SandboxMountSummary {
  target: string
  source: string
  kind: string
  readOnly: boolean
}

// SandboxCheckpointInfo is what a person reads for one checkpoint, from its
// SandboxCheckpoint object: its label, when it was saved, and whether the
// sandbox saved it on a crash.
export interface SandboxCheckpointInfo {
  label: string
  createdAt?: Date
  crash: boolean
}

export interface SandboxFixtureMetadata {
  name: string
  backendId: string
  engine?: string
  isolationFloor: string
  networkMode: string
  // deviceLabel is the hosting Device's own label, empty until it is read or
  // when the Device has none. The Device key lives in the viewer state.
  deviceLabel: string
  milliCpu: number
  memoryBytes: number
  gpuCards: number
  mounts: SandboxMountSummary[]
  // checkpoints holds each read checkpoint's info by its key; a key not yet
  // read is missing.
  checkpoints: Record<string, SandboxCheckpointInfo>
  errorMessage: string
  crashLogText: string
  lastFrameLabel: string
  terminalLines: string[]
}

export interface SandboxViewerState {
  phase: SandboxViewerPhase
  // hasDisplay is whether the sandbox has a screen: its spec asks for a
  // graphical display or a display object is linked. Without one the viewer
  // offers no Screen view and no Take control.
  hasDisplay: boolean
  hasCheckpoint: boolean
  humanInput: boolean
  hasCrashArtifacts: boolean
  activeTab: SandboxWorkspaceTab
  changedElsewhere: boolean
  deleted: boolean
  errorMessage: string
  activeCheckpointKey: string
  checkpointKeys: string[]
  lastRevision: bigint
  backendId: string
  deviceKey: string
}

interface SandboxWorldSyncPayload {
  phase: SandboxViewerPhase
  hasDisplay: boolean
  hasCheckpoint: boolean
  hasCrashArtifacts: boolean
  activeCheckpointKey: string
  checkpointKeys: string[]
  errorMessage: string
  backendId: string
  deviceKey: string
}

export type SandboxViewerEvent =
  | { type: 'click_boot'; waitForDevice?: boolean }
  | { type: 'device_ready' }
  | { type: 'click_cancel' }
  | { type: 'guest_ready' }
  | { type: 'guest_crash'; errorMessage?: string }
  | { type: 'click_take_control' }
  | { type: 'click_release_control' }
  | { type: 'click_snapshot' }
  | { type: 'snapshot_done'; checkpointKey?: string }
  | { type: 'click_stop' }
  | {
      type: 'click_restore'
      // checkpointKey names the checkpoint to resume, one of checkpointKeys.
      checkpointKey: string
      abiMismatch?: boolean
      errorMessage?: string
    }
  | { type: 'click_cold_boot_disk' }
  | { type: 'select_tab'; tab: SandboxWorkspaceTab }
  | {
      type: 'world_sync'
      payload: SandboxWorldSyncPayload
      revision: bigint
      externalWriter?: boolean
    }
  | { type: 'dismiss_changed_elsewhere' }
  | { type: 'object_deleted' }

/** createInitialSandboxViewerState returns the initial dormant viewer state. */
export function createInitialSandboxViewerState(
  init?: Partial<SandboxViewerState>,
): SandboxViewerState {
  const phase = init?.phase ?? 'dormant'
  const checkpointKeys = init?.checkpointKeys ?? []
  const activeCheckpointKey =
    init?.activeCheckpointKey ?? checkpointKeys.at(-1) ?? ''
  const hasCheckpoint =
    init?.hasCheckpoint ??
    (activeCheckpointKey.length > 0 || checkpointKeys.length > 0)
  const humanInput = phase === 'running_control'
  const hasCrashArtifacts =
    phase === 'failed' ? true : (init?.hasCrashArtifacts ?? false)
  const hasDisplay = init?.hasDisplay ?? true

  return {
    phase,
    hasDisplay,
    hasCheckpoint,
    humanInput,
    hasCrashArtifacts,
    activeTab: viewFor(hasDisplay, init?.activeTab ?? 'screen'),
    changedElsewhere: init?.changedElsewhere ?? false,
    deleted: init?.deleted ?? false,
    errorMessage: init?.errorMessage ?? '',
    activeCheckpointKey,
    checkpointKeys,
    lastRevision: init?.lastRevision ?? 0n,
    backendId: init?.backendId ?? '',
    deviceKey: init?.deviceKey ?? '',
  }
}

// viewFor returns the view to show: the Screen view needs a display, so a
// sandbox without one shows Terminal in its place.
function viewFor(
  hasDisplay: boolean,
  tab: SandboxWorkspaceTab,
): SandboxWorkspaceTab {
  return tab === 'screen' && !hasDisplay ? 'terminal' : tab
}

/**
 * workspaceViews returns the views a running sandbox offers: Screen only with
 * a display.
 */
export function workspaceViews(
  state: SandboxViewerState,
): SandboxWorkspaceTab[] {
  const all: SandboxWorkspaceTab[] = [
    'screen',
    'terminal',
    'files',
    'checkpoints',
  ]
  return state.hasDisplay ? all : all.filter((v) => v !== 'screen')
}

/**
 * shownActions returns the exact set of actions rendered for the current state,
 * matching ShownActions in SandboxViewerScreen.tla.
 */
export function shownActions(
  state: SandboxViewerState,
): ReadonlySet<SandboxViewerActionId> {
  if (state.deleted) {
    return new Set()
  }
  switch (state.phase) {
    case 'dormant':
      return state.hasCheckpoint
        ? new Set(['boot', 'restore'])
        : new Set(['boot'])
    case 'waiting_device':
      return new Set(['cancel'])
    case 'booting':
      return new Set(['stop'])
    case 'running_watch':
      return running(state, state.hasDisplay ? ['take_control'] : [])
    case 'running_control':
      return running(state, ['release_control'])
    case 'snapshotting':
      return new Set(['stop'])
    case 'abi_mismatch':
      return new Set(['cold_boot_disk', 'cancel'])
    case 'failed':
      return state.hasCheckpoint
        ? new Set(['boot', 'restore'])
        : new Set(['boot'])
  }
}

// running is a running sandbox's presses: extra, then Save checkpoint, Restore
// when a checkpoint exists, and Stop, as Running in the spec.
function running(
  state: SandboxViewerState,
  extra: SandboxViewerActionId[],
): ReadonlySet<SandboxViewerActionId> {
  return new Set<SandboxViewerActionId>([
    ...extra,
    'snapshot',
    ...(state.hasCheckpoint ? (['restore'] as const) : []),
    'stop',
  ])
}

/**
 * allowedActions returns the exact set of actions permitted in the current
 * state, matching AllowedActions in SandboxViewerScreen.tla.
 */
function allowedActions(
  state: SandboxViewerState,
): ReadonlySet<SandboxViewerActionId> {
  return shownActions(state)
}

/**
 * checkSandboxViewerInvariants checks the TLA+ invariants of
 * SandboxViewerScreen.tla and returns any violation messages.
 */
export function checkSandboxViewerInvariants(
  state: SandboxViewerState,
): string[] {
  const violations: string[] = []
  const shown = shownActions(state)
  const allowed = allowedActions(state)

  for (const act of shown) {
    if (!allowed.has(act)) {
      violations.push(`EveryShownActionWorks violated: ${act}`)
    }
  }
  if (state.humanInput && state.phase !== 'running_control') {
    violations.push(
      `ControlOnlyWhenRunning violated: humanInput=true in phase=${state.phase}`,
    )
  }
  const onScreen = state.activeTab === 'screen'
  if (state.humanInput && !(onScreen && state.hasDisplay)) {
    violations.push('ControlOnlyOnScreen violated')
  }
  if (onScreen && !state.hasDisplay) {
    violations.push('NoScreenWithoutDisplay violated')
  }
  if (
    state.activeCheckpointKey &&
    !state.checkpointKeys.includes(state.activeCheckpointKey)
  ) {
    violations.push(
      `RestoreNamesAKnownCheckpoint violated: ${state.activeCheckpointKey}`,
    )
  }
  if (
    (state.phase === 'booting' ||
      state.phase === 'running_watch' ||
      state.phase === 'running_control' ||
      state.phase === 'snapshotting') &&
    shown.has('boot')
  ) {
    violations.push(`NoBootWhileActive violated in phase=${state.phase}`)
  }
  if (state.phase === 'failed' && !state.hasCrashArtifacts) {
    violations.push('CrashViewKeepsArtifacts violated: missing crash artifacts')
  }
  return violations
}

/**
 * sandboxViewerReducer transitions the SandboxViewer state according to
 * SandboxViewerScreen.tla plus external-writer and object-deletion handling.
 */
export function sandboxViewerReducer(
  state: SandboxViewerState,
  event: SandboxViewerEvent,
): SandboxViewerState {
  if (event.type === 'object_deleted') {
    return {
      ...state,
      deleted: true,
      humanInput: false,
      changedElsewhere: false,
    }
  }
  if (state.deleted) {
    return state
  }

  const actions = shownActions(state)

  switch (event.type) {
    case 'click_boot': {
      if (!actions.has('boot')) return state
      return {
        ...state,
        phase: event.waitForDevice ? 'waiting_device' : 'booting',
        humanInput: false,
        errorMessage: '',
      }
    }

    case 'device_ready': {
      if (state.phase !== 'waiting_device') return state
      return {
        ...state,
        phase: 'booting',
        humanInput: false,
      }
    }

    case 'click_cancel': {
      if (!actions.has('cancel')) return state
      return {
        ...state,
        phase: 'dormant',
        humanInput: false,
        errorMessage: '',
      }
    }

    case 'guest_ready': {
      if (state.phase !== 'booting') return state
      return {
        ...state,
        phase: 'running_watch',
        humanInput: false,
        errorMessage: '',
      }
    }

    case 'guest_crash': {
      if (
        state.phase !== 'booting' &&
        state.phase !== 'running_watch' &&
        state.phase !== 'running_control'
      ) {
        return state
      }
      return {
        ...state,
        phase: 'failed',
        humanInput: false,
        hasCrashArtifacts: true,
        errorMessage: event.errorMessage ?? state.errorMessage,
      }
    }

    case 'click_take_control': {
      if (!actions.has('take_control')) return state
      return {
        ...state,
        phase: 'running_control',
        humanInput: true,
        activeTab: 'screen',
      }
    }

    case 'click_release_control': {
      if (!actions.has('release_control')) return state
      return {
        ...state,
        phase: 'running_watch',
        humanInput: false,
      }
    }

    case 'click_snapshot': {
      if (!actions.has('snapshot')) return state
      return {
        ...state,
        phase: 'snapshotting',
        humanInput: false,
      }
    }

    case 'snapshot_done': {
      if (state.phase !== 'snapshotting') return state
      const key =
        event.checkpointKey ??
        `sandbox-checkpoint/cp-${state.checkpointKeys.length + 1}`
      const checkpointKeys = state.checkpointKeys.includes(key)
        ? state.checkpointKeys
        : [...state.checkpointKeys, key]
      return {
        ...state,
        phase: 'running_watch',
        hasCheckpoint: true,
        humanInput: false,
        activeCheckpointKey: key,
        checkpointKeys,
      }
    }

    case 'click_stop': {
      if (!actions.has('stop')) return state
      return {
        ...state,
        phase: 'dormant',
        humanInput: false,
      }
    }

    case 'click_restore': {
      if (
        !actions.has('restore') ||
        !state.checkpointKeys.includes(event.checkpointKey)
      ) {
        return state
      }
      const activeCheckpointKey = event.checkpointKey
      if (event.abiMismatch) {
        return {
          ...state,
          phase: 'abi_mismatch',
          humanInput: false,
          activeCheckpointKey,
          errorMessage:
            event.errorMessage ??
            'Checkpoint backend ABI differs from this Device. Cold-boot from the disk overlay or cancel.',
        }
      }
      return {
        ...state,
        phase: 'booting',
        humanInput: false,
        errorMessage: '',
        activeCheckpointKey,
      }
    }

    case 'click_cold_boot_disk': {
      if (!actions.has('cold_boot_disk') || !state.hasCheckpoint) return state
      return {
        ...state,
        phase: 'booting',
        humanInput: false,
        errorMessage: '',
      }
    }

    case 'select_tab': {
      if (state.activeTab === event.tab) return state
      if (event.tab === 'screen' && !state.hasDisplay) return state
      return {
        ...state,
        activeTab: event.tab,
        humanInput: event.tab === 'screen' ? state.humanInput : false,
        phase:
          event.tab !== 'screen' && state.phase === 'running_control'
            ? 'running_watch'
            : state.phase,
      }
    }

    case 'world_sync': {
      // Keep human control active while the sandbox stays running with a
      // display, even when another Device commits non-disruptive metadata or
      // observation updates.
      const nextPhase =
        event.payload.phase === 'running_watch' &&
        state.phase === 'running_control' &&
        event.payload.hasDisplay
          ? 'running_control'
          : event.payload.phase
      // Control needs the screen, so a sync that drops the display ends it.
      const nextControl =
        nextPhase === 'running_control' && event.payload.hasDisplay
      const isExternal =
        Boolean(event.externalWriter) &&
        state.lastRevision > 0n &&
        event.revision > state.lastRevision
      return {
        ...state,
        phase:
          nextPhase === 'running_control' && !nextControl
            ? 'running_watch'
            : nextPhase,
        humanInput: nextControl,
        hasDisplay: event.payload.hasDisplay,
        activeTab: viewFor(event.payload.hasDisplay, state.activeTab),
        hasCheckpoint: event.payload.hasCheckpoint,
        hasCrashArtifacts:
          nextPhase === 'failed'
            ? true
            : event.payload.hasCrashArtifacts || state.hasCrashArtifacts,
        activeCheckpointKey: event.payload.activeCheckpointKey,
        checkpointKeys: event.payload.checkpointKeys,
        errorMessage: event.payload.errorMessage,
        backendId: event.payload.backendId,
        deviceKey: event.payload.deviceKey,
        lastRevision: event.revision,
        changedElsewhere: isExternal ? true : state.changedElsewhere,
      }
    }

    case 'dismiss_changed_elsewhere': {
      if (!state.changedElsewhere) return state
      return {
        ...state,
        changedElsewhere: false,
      }
    }
  }
}

/**
 * phaseLabel returns the bar chip's word for a phase: the sandbox's
 * lifecycle in one plain word. Control is an input mode of a running
 * sandbox, so running_control reads Running too; its notice row and the
 * Release control press say who holds the input.
 */
export function phaseLabel(phase: SandboxViewerPhase): string {
  switch (phase) {
    case 'dormant':
      return 'Stopped'
    case 'waiting_device':
      return 'Waiting'
    case 'booting':
      return 'Booting'
    case 'running_watch':
      return 'Running'
    case 'running_control':
      return 'Running'
    case 'snapshotting':
      return 'Saving checkpoint'
    case 'abi_mismatch':
      return "Can't resume"
    case 'failed':
      return 'Failed'
  }
}
