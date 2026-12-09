import { useEffect, type ReactNode } from 'react'
import {
  LuCamera,
  LuCircleAlert,
  LuFolder,
  LuHistory,
  LuLoader,
  LuMonitor,
  LuMousePointerClick,
  LuPlay,
  LuRotateCcw,
  LuShieldAlert,
  LuSquare,
  LuSquareTerminal,
  LuX,
} from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import { Button } from '@s4wave/web/ui/button.js'

import { FrameView } from '../frame/FrameView.js'
import type { FrameSource } from '../frame/play-frames.js'
import {
  phaseLabel,
  shownActions,
  type SandboxFixtureMetadata,
  type SandboxViewerActionId,
  type SandboxViewerState,
  type SandboxWorkspaceTab,
} from './state.js'

export interface SandboxViewerBodyProps {
  state: SandboxViewerState
  metadata: SandboxFixtureMetadata
  frameSource?: FrameSource
  stageSlot?: ReactNode
  terminalSlot?: ReactNode
  actionError?: string
  onAction: (action: SandboxViewerActionId) => void
  onSelectTab: (tab: SandboxWorkspaceTab) => void
  onDismissChangedElsewhere: () => void
}

function formatMemory(bytes: number): string {
  if (bytes <= 0) return 'Default'
  const gib = bytes / (1024 * 1024 * 1024)
  if (gib >= 1) return `${gib.toFixed(gib % 1 === 0 ? 0 : 1)} GiB`
  const mib = Math.round(bytes / (1024 * 1024))
  return `${mib} MiB`
}

function formatCpu(milliCpu: number): string {
  if (milliCpu <= 0) return 'Default'
  const cores = milliCpu / 1000
  return `${cores.toFixed(cores % 1 === 0 ? 0 : 1)} vCPU`
}

function phaseBadgeTone(phase: SandboxViewerState['phase']): string {
  switch (phase) {
    case 'running_watch':
    case 'running_control':
      return 'border-emerald-500/40 bg-emerald-500/10 text-emerald-300'
    case 'waiting_device':
    case 'abi_mismatch':
      return 'border-amber-500/40 bg-amber-500/10 text-yellow-400'
    case 'booting':
    case 'snapshotting':
      return 'border-primary/40 bg-primary/10 text-primary'
    case 'failed':
      return 'border-destructive/40 bg-destructive/10 text-destructive'
    case 'dormant':
      return 'border-border bg-background-secondary text-foreground-alt'
  }
}

/**
 * SandboxViewerBody renders the spacewave/sandbox ObjectViewer inside a
 * resizable pane using container queries and strict controls-from-contract
 * matching SandboxViewerScreen.tla.
 */
export function SandboxViewerBody({
  state,
  metadata,
  frameSource,
  stageSlot,
  terminalSlot,
  actionError,
  onAction,
  onSelectTab,
  onDismissChangedElsewhere,
}: SandboxViewerBodyProps) {
  // Release human keyboard/pointer takeover on Escape while running_control.
  useEffect(() => {
    if (!state.humanInput) return
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault()
        onAction('release_control')
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [state.humanInput, onAction])

  if (state.deleted) {
    return (
      <div
        data-testid="sandbox-viewer-root"
        data-phase="deleted"
        className="bg-background-primary text-foreground @container flex h-full w-full min-w-0 flex-col items-center justify-center overflow-auto p-4 text-center"
      >
        <div className="border-border bg-background-secondary flex max-w-sm flex-col items-center gap-2 rounded-lg border p-4">
          <LuCircleAlert className="text-foreground-alt size-5 shrink-0" />
          <p className="text-sm font-medium">Sandbox deleted</p>
          <p className="text-foreground-alt text-xs">
            This sandbox was removed by another writer. Close this tab or open
            another Space object.
          </p>
        </div>
      </div>
    )
  }

  const backendLabel = state.backendId || metadata.backendId || 'auto'
  const deviceLabel = state.deviceName || metadata.deviceName
  const checkpointList =
    state.checkpointKeys.length > 0
      ? state.checkpointKeys
      : metadata.checkpointKeys
  const activeCheckpoint =
    state.activeCheckpointKey || metadata.activeCheckpointKey

  return (
    <div
      data-testid="sandbox-viewer-root"
      data-phase={state.phase}
      data-human-input={state.humanInput ? 'true' : 'false'}
      className="bg-background-primary text-foreground @container flex h-full w-full min-w-0 flex-col overflow-hidden"
    >
      <SandboxActionBar
        state={state}
        backendLabel={backendLabel}
        deviceLabel={deviceLabel}
        onAction={onAction}
      />

      {state.changedElsewhere && (
        <div
          data-testid="sandbox-changed-elsewhere"
          role="status"
          className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-amber-500/30 bg-amber-500/10 px-3 py-1.5 text-xs text-yellow-400"
        >
          <span className="min-w-0">
            Updated by another writer; showing latest Space state.
          </span>
          <Button size="xs" variant="ghost" onClick={onDismissChangedElsewhere}>
            Dismiss
          </Button>
        </div>
      )}

      {actionError && (
        <div
          role="alert"
          className="border-destructive/30 bg-destructive/10 text-destructive shrink-0 border-b px-3 py-1.5 text-xs"
        >
          {actionError}
        </div>
      )}

      <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-auto">
        <SandboxPhaseContent
          state={state}
          metadata={metadata}
          backendLabel={backendLabel}
          deviceLabel={deviceLabel}
          checkpointList={checkpointList}
          activeCheckpoint={activeCheckpoint}
          frameSource={frameSource}
          stageSlot={stageSlot}
          terminalSlot={terminalSlot}
          onAction={onAction}
          onSelectTab={onSelectTab}
        />
      </div>
    </div>
  )
}

function SandboxActionBar({
  state,
  backendLabel,
  deviceLabel,
  onAction,
}: {
  state: SandboxViewerState
  backendLabel: string
  deviceLabel: string
  onAction: (action: SandboxViewerActionId) => void
}) {
  const actions = shownActions(state)
  const spinning =
    state.phase === 'booting' ||
    state.phase === 'waiting_device' ||
    state.phase === 'snapshotting'

  return (
    <div
      data-testid="sandbox-action-bar"
      className="border-border bg-background-secondary/60 flex shrink-0 flex-wrap items-center justify-between gap-2 border-b px-3 py-2"
    >
      <div className="flex min-w-0 flex-wrap items-center gap-1.5">
        <span
          data-testid="sandbox-phase-badge"
          className={cn(
            'inline-flex items-center gap-1.5 rounded-full border px-2 py-0.5 text-xs font-medium whitespace-nowrap',
            phaseBadgeTone(state.phase),
          )}
        >
          {spinning && <LuLoader className="size-3 shrink-0 animate-spin" />}
          {phaseLabel(state.phase)}
        </span>
        <span className="border-border bg-background-primary text-foreground-alt text-metadata rounded border px-1.5 py-0.5 font-mono whitespace-nowrap">
          {backendLabel}
        </span>
        {deviceLabel && (
          <span className="text-foreground-alt hidden truncate text-xs @sm:inline">
            on {deviceLabel}
          </span>
        )}
      </div>

      <div className="flex min-w-0 flex-wrap items-center gap-1.5">
        {actions.has('boot') && (
          <Button
            size="sm"
            data-testid="sandbox-action-boot"
            onClick={() => onAction('boot')}
          >
            <LuPlay className="size-3.5 shrink-0" />
            Boot
          </Button>
        )}
        {actions.has('restore') && (
          <Button
            size="sm"
            variant="outline"
            data-testid="sandbox-action-restore"
            onClick={() => onAction('restore')}
          >
            <LuRotateCcw className="size-3.5 shrink-0" />
            Restore
          </Button>
        )}
        {actions.has('take_control') && (
          <Button
            size="sm"
            data-testid="sandbox-action-take-control"
            onClick={() => onAction('take_control')}
          >
            <LuMousePointerClick className="size-3.5 shrink-0" />
            Take Control
          </Button>
        )}
        {actions.has('release_control') && (
          <Button
            size="sm"
            variant="secondary"
            data-testid="sandbox-action-release-control"
            onClick={() => onAction('release_control')}
          >
            <LuX className="size-3.5 shrink-0" />
            Release (Esc)
          </Button>
        )}
        {actions.has('snapshot') && (
          <Button
            size="sm"
            variant="outline"
            data-testid="sandbox-action-snapshot"
            onClick={() => onAction('snapshot')}
          >
            <LuCamera className="size-3.5 shrink-0" />
            Snapshot
          </Button>
        )}
        {actions.has('cold_boot_disk') && (
          <Button
            size="sm"
            data-testid="sandbox-action-cold-boot-disk"
            onClick={() => onAction('cold_boot_disk')}
          >
            <LuPlay className="size-3.5 shrink-0" />
            Disk-only cold boot
          </Button>
        )}
        {actions.has('cancel') && (
          <Button
            size="sm"
            variant="outline"
            data-testid="sandbox-action-cancel"
            onClick={() => onAction('cancel')}
          >
            <LuX className="size-3.5 shrink-0" />
            Cancel
          </Button>
        )}
        {actions.has('stop') && (
          <Button
            size="sm"
            variant="outline"
            data-testid="sandbox-action-stop"
            onClick={() => onAction('stop')}
          >
            <LuSquare className="size-3.5 shrink-0" />
            Stop
          </Button>
        )}
      </div>
    </div>
  )
}

function SandboxPhaseContent({
  state,
  metadata,
  backendLabel,
  deviceLabel,
  checkpointList,
  activeCheckpoint,
  frameSource,
  stageSlot,
  terminalSlot,
  onAction,
  onSelectTab,
}: {
  state: SandboxViewerState
  metadata: SandboxFixtureMetadata
  backendLabel: string
  deviceLabel: string
  checkpointList: string[]
  activeCheckpoint: string
  frameSource?: FrameSource
  stageSlot?: ReactNode
  terminalSlot?: ReactNode
  onAction: (action: SandboxViewerActionId) => void
  onSelectTab: (tab: SandboxWorkspaceTab) => void
}) {
  switch (state.phase) {
    case 'dormant':
      return (
        <SandboxDormantCard
          metadata={metadata}
          backendLabel={backendLabel}
          hasCheckpoint={state.hasCheckpoint}
          activeCheckpoint={activeCheckpoint}
        />
      )
    case 'waiting_device':
    case 'booting':
      return (
        <SandboxProgressView
          phase={state.phase}
          metadata={metadata}
          backendLabel={backendLabel}
          deviceLabel={deviceLabel}
        />
      )
    case 'abi_mismatch':
      return (
        <SandboxAbiMismatchView
          errorMessage={state.errorMessage || metadata.errorMessage}
          activeCheckpoint={activeCheckpoint}
        />
      )
    case 'failed':
      return (
        <SandboxCrashView
          metadata={metadata}
          errorMessage={state.errorMessage}
        />
      )
    case 'running_watch':
    case 'running_control':
    case 'snapshotting':
      return (
        <SandboxRunningWorkspace
          state={state}
          metadata={metadata}
          backendLabel={backendLabel}
          deviceLabel={deviceLabel}
          checkpointList={checkpointList}
          activeCheckpoint={activeCheckpoint}
          frameSource={frameSource}
          stageSlot={stageSlot}
          terminalSlot={terminalSlot}
          onAction={onAction}
          onSelectTab={onSelectTab}
        />
      )
  }
}

function SandboxDormantCard({
  metadata,
  backendLabel,
  hasCheckpoint,
  activeCheckpoint,
}: {
  metadata: SandboxFixtureMetadata
  backendLabel: string
  hasCheckpoint: boolean
  activeCheckpoint: string
}) {
  const resources = `${formatCpu(metadata.milliCpu)} · ${formatMemory(metadata.memoryBytes)}${metadata.gpuCards > 0 ? ` · ${metadata.gpuCards} GPU` : ''}`
  return (
    <div
      data-testid="sandbox-dormant-card"
      className="flex flex-1 flex-col gap-3 p-3 @md:p-4"
    >
      <div className="border-border bg-background-secondary/50 grid grid-cols-1 gap-2 rounded-lg border p-3 @sm:grid-cols-2 @lg:grid-cols-4">
        <FactCell label="Backend" value={backendLabel} mono />
        <FactCell label="Isolation" value={metadata.isolationFloor} />
        <FactCell label="Resources" value={resources} />
        <FactCell label="Network" value={metadata.networkMode} />
      </div>

      {metadata.mounts.length > 0 && (
        <div className="border-border bg-background-secondary/40 flex flex-col gap-1.5 rounded-lg border p-3">
          <p className="text-foreground-alt text-metadata font-semibold tracking-wider uppercase">
            Mounted folders
          </p>
          <ul className="flex flex-col gap-1">
            {metadata.mounts.map((mount) => (
              <li
                key={`${mount.target}-${mount.source}`}
                className="flex flex-wrap items-center justify-between gap-2 text-xs"
              >
                <span className="font-mono break-all">{mount.target}</span>
                <span className="text-foreground-alt text-metadata truncate">
                  {mount.source} ({mount.readOnly ? 'ro' : 'rw'})
                </span>
              </li>
            ))}
          </ul>
        </div>
      )}

      {hasCheckpoint && activeCheckpoint && (
        <div className="border-border bg-background-secondary/40 flex flex-wrap items-center justify-between gap-2 rounded-lg border p-3 text-xs">
          <div className="min-w-0">
            <p className="text-foreground-alt text-metadata font-semibold tracking-wider uppercase">
              Latest checkpoint
            </p>
            <p className="truncate font-mono">{activeCheckpoint}</p>
          </div>
          <span className="text-foreground-alt text-metadata">
            Restore resumes from frozen overlay and memory state
          </span>
        </div>
      )}
    </div>
  )
}

function SandboxProgressView({
  phase,
  metadata,
  backendLabel,
  deviceLabel,
}: {
  phase: 'waiting_device' | 'booting'
  metadata: SandboxFixtureMetadata
  backendLabel: string
  deviceLabel: string
}) {
  const title =
    phase === 'waiting_device'
      ? 'Waiting for a capable Device and Forge Worker capacity'
      : `Booting ${backendLabel} sandbox`
  const detail =
    phase === 'waiting_device'
      ? `Requires ${metadata.isolationFloor}${metadata.gpuCards > 0 ? ` and ${metadata.gpuCards} GPU` : ''}. Admission never downgrades isolation.`
      : deviceLabel
        ? `Starting guest on ${deviceLabel}…`
        : 'Preparing root filesystem and attaching live channels…'

  return (
    <div
      data-testid="sandbox-progress-view"
      className="flex flex-1 flex-col items-center justify-center gap-3 p-4 text-center"
    >
      <div className="border-border bg-background-secondary/60 flex max-w-md flex-col items-center gap-2 rounded-lg border p-4">
        <LuLoader className="text-primary size-5 animate-spin" />
        <p className="text-sm font-medium">{title}</p>
        <p className="text-foreground-alt text-xs">{detail}</p>
      </div>
    </div>
  )
}

function SandboxAbiMismatchView({
  errorMessage,
  activeCheckpoint,
}: {
  errorMessage: string
  activeCheckpoint: string
}) {
  return (
    <div
      data-testid="sandbox-abi-mismatch-view"
      className="flex flex-1 flex-col items-center justify-center p-4"
    >
      <div className="flex max-w-lg flex-col gap-2 rounded-lg border border-amber-500/40 bg-amber-500/10 p-4">
        <div className="flex items-center gap-2 text-yellow-400">
          <LuShieldAlert className="size-5 shrink-0" />
          <p className="text-sm font-semibold">
            Checkpoint ABI mismatch — restore blocked
          </p>
        </div>
        <p className="text-foreground-alt text-xs leading-relaxed">
          {errorMessage ||
            'This checkpoint memory stream was captured on a different backend ABI version. Choose Disk-only cold boot to keep the saved filesystem overlay and boot cleanly, or Cancel to stay dormant.'}
        </p>
        {activeCheckpoint && (
          <p className="text-foreground-alt text-metadata truncate font-mono">
            Checkpoint: {activeCheckpoint}
          </p>
        )}
      </div>
    </div>
  )
}

function SandboxCrashView({
  metadata,
  errorMessage,
}: {
  metadata: SandboxFixtureMetadata
  errorMessage: string
}) {
  return (
    <div
      data-testid="sandbox-crash-view"
      className="grid min-h-0 flex-1 grid-cols-1 gap-3 p-3 @md:grid-cols-2 @md:p-4"
    >
      <div
        data-testid="sandbox-crash-last-frame"
        className="border-destructive/30 bg-background-secondary/60 flex min-h-36 flex-col gap-2 rounded-lg border p-3"
      >
        <div className="flex items-center justify-between gap-2">
          <span className="text-destructive flex items-center gap-1.5 text-xs font-semibold">
            <LuCircleAlert className="size-3.5 shrink-0" />
            Last display frame
          </span>
          <span className="text-foreground-alt text-metadata">
            Retained on crash
          </span>
        </div>
        <div className="border-border bg-background-primary text-foreground-alt flex min-h-24 flex-1 items-center justify-center rounded border p-3 text-center text-xs">
          {metadata.lastFrameLabel || 'Last captured guest frame retained'}
        </div>
      </div>

      <div
        data-testid="sandbox-crash-logs"
        className="border-border bg-background-secondary/60 flex min-h-36 flex-col gap-2 rounded-lg border p-3"
      >
        <span className="text-xs font-semibold">Serial & crash logs</span>
        {errorMessage && (
          <p className="text-destructive text-xs break-words">{errorMessage}</p>
        )}
        <pre className="border-border bg-background-primary text-foreground-alt text-metadata min-h-24 flex-1 overflow-auto rounded border p-2 font-mono leading-relaxed break-words whitespace-pre-wrap">
          {metadata.crashLogText || 'No serial log lines captured before exit.'}
        </pre>
      </div>
    </div>
  )
}

function SandboxRunningWorkspace({
  state,
  metadata,
  backendLabel,
  deviceLabel,
  checkpointList,
  activeCheckpoint,
  frameSource,
  stageSlot,
  terminalSlot,
  onAction,
  onSelectTab,
}: {
  state: SandboxViewerState
  metadata: SandboxFixtureMetadata
  backendLabel: string
  deviceLabel: string
  checkpointList: string[]
  activeCheckpoint: string
  frameSource?: FrameSource
  stageSlot?: ReactNode
  terminalSlot?: ReactNode
  onAction: (action: SandboxViewerActionId) => void
  onSelectTab: (tab: SandboxWorkspaceTab) => void
}) {
  return (
    <div
      data-testid="sandbox-running-workspace"
      className="flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden"
    >
      <div
        role="tablist"
        aria-label="Sandbox workspace views"
        className="border-border bg-background-primary flex shrink-0 flex-wrap items-center gap-1 border-b px-2 py-1"
      >
        <WorkspaceTabButton
          active={state.activeTab === 'screen'}
          icon={<LuMonitor className="size-3.5 shrink-0" />}
          label="Screen"
          testId="sandbox-tab-screen"
          onClick={() => onSelectTab('screen')}
        />
        <WorkspaceTabButton
          active={state.activeTab === 'terminal'}
          icon={<LuSquareTerminal className="size-3.5 shrink-0" />}
          label="Terminal"
          testId="sandbox-tab-terminal"
          onClick={() => onSelectTab('terminal')}
        />
        <WorkspaceTabButton
          active={state.activeTab === 'files'}
          icon={<LuFolder className="size-3.5 shrink-0" />}
          label="Files"
          testId="sandbox-tab-files"
          onClick={() => onSelectTab('files')}
        />
        <WorkspaceTabButton
          active={state.activeTab === 'checkpoints'}
          icon={<LuHistory className="size-3.5 shrink-0" />}
          label={`Checkpoints${checkpointList.length > 0 ? ` (${checkpointList.length})` : ''}`}
          testId="sandbox-tab-checkpoints"
          onClick={() => onSelectTab('checkpoints')}
        />
      </div>

      {state.phase === 'snapshotting' && (
        <div
          data-testid="sandbox-snapshotting-banner"
          role="status"
          className="border-primary/30 bg-primary/10 text-primary flex shrink-0 items-center gap-2 border-b px-3 py-1.5 text-xs"
        >
          <LuLoader className="size-3.5 shrink-0 animate-spin" />
          Saving content-addressed checkpoint…
        </div>
      )}

      {state.phase === 'running_control' && (
        <div
          data-testid="sandbox-control-banner"
          role="status"
          className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-emerald-500/30 bg-emerald-500/10 px-3 py-1 text-xs text-emerald-300"
        >
          <span>Keyboard & pointer routed to guest</span>
          <span className="text-metadata font-mono">Press Esc to release</span>
        </div>
      )}

      <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-auto">
        <SandboxWorkspaceTabPanel
          state={state}
          metadata={metadata}
          backendLabel={backendLabel}
          deviceLabel={deviceLabel}
          checkpointList={checkpointList}
          activeCheckpoint={activeCheckpoint}
          frameSource={frameSource}
          stageSlot={stageSlot}
          terminalSlot={terminalSlot}
          onAction={onAction}
        />
      </div>
    </div>
  )
}

function SandboxWorkspaceTabPanel({
  state,
  metadata,
  backendLabel,
  deviceLabel,
  checkpointList,
  activeCheckpoint,
  frameSource,
  stageSlot,
  terminalSlot,
  onAction,
}: {
  state: SandboxViewerState
  metadata: SandboxFixtureMetadata
  backendLabel: string
  deviceLabel: string
  checkpointList: string[]
  activeCheckpoint: string
  frameSource?: FrameSource
  stageSlot?: ReactNode
  terminalSlot?: ReactNode
  onAction: (action: SandboxViewerActionId) => void
}) {
  switch (state.activeTab) {
    case 'screen':
      return (
        <ScreenTabPanel
          state={state}
          metadata={metadata}
          backendLabel={backendLabel}
          deviceLabel={deviceLabel}
          frameSource={frameSource}
          stageSlot={stageSlot}
        />
      )
    case 'terminal':
      return (
        <TerminalTabPanel
          metadata={metadata}
          backendLabel={backendLabel}
          terminalSlot={terminalSlot}
        />
      )
    case 'files':
      return <FilesTabPanel mounts={metadata.mounts} />
    case 'checkpoints':
      return (
        <CheckpointsTabPanel
          checkpointList={checkpointList}
          activeCheckpoint={activeCheckpoint}
          canRestore={shownActions(state).has('restore')}
          onRestore={() => onAction('restore')}
        />
      )
  }
}

function ScreenTabPanel({
  state,
  metadata,
  backendLabel,
  deviceLabel,
  frameSource,
  stageSlot,
}: {
  state: SandboxViewerState
  metadata: SandboxFixtureMetadata
  backendLabel: string
  deviceLabel: string
  frameSource?: FrameSource
  stageSlot?: ReactNode
}) {
  return (
    <div
      data-testid="sandbox-screen-stage"
      className="flex min-h-0 flex-1 flex-col"
    >
      {stageSlot ? (
        stageSlot
      ) : frameSource ? (
        <FrameView
          source={frameSource}
          label={metadata.name || 'Sandbox Display'}
          device={deviceLabel}
        />
      ) : (
        <div className="bg-background-primary flex min-h-40 flex-1 flex-col items-center justify-center gap-2 p-4 text-center">
          <LuMonitor className="text-foreground-alt size-6" />
          <p className="text-xs font-medium">
            {backendLabel === 'wasm-vm'
              ? `Browser ${metadata.engine || 'wasivm'} display stage ready`
              : 'Live display channel attached'}
          </p>
          <p className="text-foreground-alt text-metadata max-w-sm">
            {state.humanInput
              ? 'Interactive input active — press Esc or Release to return focus.'
              : 'Viewing live screen in watch mode. Click Take Control to send input.'}
          </p>
        </div>
      )}
    </div>
  )
}

function TerminalTabPanel({
  metadata,
  backendLabel,
  terminalSlot,
}: {
  metadata: SandboxFixtureMetadata
  backendLabel: string
  terminalSlot?: ReactNode
}) {
  return (
    <div
      data-testid="sandbox-terminal-panel"
      className="flex min-h-0 flex-1 flex-col p-3"
    >
      {terminalSlot ?? (
        <pre className="border-border bg-background-secondary/70 text-foreground-alt min-h-36 flex-1 overflow-auto rounded-lg border p-3 font-mono text-xs leading-relaxed break-words whitespace-pre-wrap">
          {metadata.terminalLines.length > 0
            ? metadata.terminalLines.join('\n')
            : `$ connected to ${backendLabel} guest console`}
        </pre>
      )}
    </div>
  )
}

function FilesTabPanel({
  mounts,
}: {
  mounts: SandboxFixtureMetadata['mounts']
}) {
  return (
    <div
      data-testid="sandbox-files-panel"
      className="flex min-h-0 flex-1 flex-col gap-2 p-3"
    >
      {mounts.length === 0 ? (
        <p className="text-foreground-alt text-xs">
          No additional Space mounts configured on this sandbox.
        </p>
      ) : (
        <ul className="flex flex-col gap-1.5">
          {mounts.map((mount) => (
            <li
              key={`${mount.target}-${mount.source}`}
              className="border-border bg-background-secondary/50 flex flex-wrap items-center justify-between gap-2 rounded-md border px-3 py-2 text-xs"
            >
              <div className="flex min-w-0 items-center gap-2">
                <LuFolder className="text-primary size-3.5 shrink-0" />
                <span className="font-mono break-all">{mount.target}</span>
              </div>
              <span className="text-foreground-alt text-metadata">
                {mount.kind} · {mount.source} ·{' '}
                {mount.readOnly ? 'read-only' : 'writable'}
              </span>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

function CheckpointsTabPanel({
  checkpointList,
  activeCheckpoint,
  canRestore,
  onRestore,
}: {
  checkpointList: string[]
  activeCheckpoint: string
  canRestore: boolean
  onRestore: () => void
}) {
  return (
    <div
      data-testid="sandbox-checkpoints-panel"
      className="flex min-h-0 flex-1 flex-col gap-2 p-3"
    >
      {checkpointList.length === 0 ? (
        <p className="text-foreground-alt text-xs">
          No checkpoints captured yet. Click Snapshot to save the current
          overlay and memory state.
        </p>
      ) : (
        <ul className="flex flex-col gap-1.5">
          {checkpointList.map((cp) => (
            <li
              key={cp}
              className="border-border bg-background-secondary/50 flex flex-wrap items-center justify-between gap-2 rounded-md border px-3 py-2 text-xs"
            >
              <div className="flex min-w-0 items-center gap-2">
                <LuHistory className="text-primary size-3.5 shrink-0" />
                <span className="truncate font-mono">{cp}</span>
              </div>
              <div className="flex items-center gap-2">
                {cp === activeCheckpoint && (
                  <span className="text-primary text-metadata font-medium">
                    Active
                  </span>
                )}
                {canRestore && (
                  <Button size="xs" variant="outline" onClick={onRestore}>
                    <LuRotateCcw className="size-3 shrink-0" />
                    Restore
                  </Button>
                )}
              </div>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

function FactCell({
  label,
  value,
  mono,
}: {
  label: string
  value: string
  mono?: boolean
}) {
  return (
    <div className="flex min-w-0 flex-col gap-0.5">
      <span className="text-foreground-alt text-metadata">{label}</span>
      <span className={cn('truncate text-xs font-medium', mono && 'font-mono')}>
        {value}
      </span>
    </div>
  )
}

function WorkspaceTabButton({
  active,
  icon,
  label,
  testId,
  onClick,
}: {
  active: boolean
  icon: ReactNode
  label: string
  testId: string
  onClick: () => void
}) {
  return (
    <button
      type="button"
      role="tab"
      aria-selected={active}
      data-testid={testId}
      onClick={onClick}
      className={cn(
        'inline-flex items-center gap-1.5 rounded-md px-2.5 py-1 text-xs font-medium whitespace-nowrap transition-colors',
        active
          ? 'bg-background-secondary text-foreground'
          : 'text-foreground-alt hover:text-foreground',
      )}
    >
      {icon}
      <span>{label}</span>
    </button>
  )
}
