import { useEffect, type ReactNode } from 'react'
import {
  LuBox,
  LuCamera,
  LuFolderOpen,
  LuMousePointerClick,
  LuPlay,
  LuRefreshCw,
  LuRotateCcw,
  LuSquare,
  LuTrash2,
  LuX,
} from 'react-icons/lu'

import {
  ViewerBar,
  type ViewerBarAction,
  type ViewerBarChoice,
} from '@s4wave/web/object/ViewerBar.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { cn } from '@s4wave/web/style/utils.js'
import { Badge, type BadgeVariant } from '@s4wave/web/ui/badge.js'
import { Button } from '@s4wave/web/ui/button.js'
import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'
import { LoadingCard } from '@s4wave/web/ui/loading/LoadingCard.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'

import { FrameView } from '../frame/FrameView.js'
import type { FrameSource } from '../frame/play-frames.js'
import {
  phaseLabel,
  shownActions,
  workspaceViews,
  type SandboxCheckpointInfo,
  type SandboxFixtureMetadata,
  type SandboxViewerActionId,
  type SandboxViewerPhase,
  type SandboxViewerState,
  type SandboxWorkspaceTab,
} from './state.js'

export interface SandboxViewerBodyProps {
  state: SandboxViewerState
  metadata: SandboxFixtureMetadata
  frameSource?: FrameSource
  // stageSlot replaces the Screen view's stage, such as the display's own
  // status while its handle is read, or a fixture's picture.
  stageSlot?: ReactNode
  terminalSlot?: ReactNode
  actionError?: string
  // onAction runs a press; Restore on a checkpoint row passes its key.
  onAction: (action: SandboxViewerActionId, checkpointKey?: string) => void
  // onOpenMount opens a UnixFS mount's source in the Space's file viewer.
  // Unset where no Space is open, such as a fixture page.
  onOpenMount?: (source: string) => void
  onSelectTab: (tab: SandboxWorkspaceTab) => void
  onDismissChangedElsewhere: () => void
  // onDismissActionError clears actionError.
  onDismissActionError?: () => void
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

const savedAt = new Intl.DateTimeFormat(undefined, {
  dateStyle: 'medium',
  timeStyle: 'short',
})

// unnamedDevice is the Device fact of a placed sandbox whose Device has no
// label.
const unnamedDevice = 'Unnamed Device'

// checkpointName names a checkpoint the way its owner does: its label, else
// when it was saved, else its place in the list until its object is read.
// A Checkpoints row already says Saved in its label, so dated drops the word
// there. The key itself shows only in Details.
function checkpointName(
  info: SandboxCheckpointInfo | undefined,
  index: number,
  dated = 'Saved ',
): string {
  if (info?.label) return info.label
  if (info?.createdAt) return dated + savedAt.format(info.createdAt)
  return `Checkpoint ${index + 1}`
}

// phaseBadge is the chip treatment of each phase: a phase that is changing
// pulses its dot.
const phaseBadge: Record<
  SandboxViewerPhase,
  { variant: BadgeVariant; busy?: boolean }
> = {
  dormant: { variant: 'muted' },
  waiting_device: { variant: 'subtle', busy: true },
  booting: { variant: 'subtle', busy: true },
  running_watch: { variant: 'success' },
  // Control is an input mode of a running sandbox; the notice row under the
  // bar names it, so the chip keeps Running's colour.
  running_control: { variant: 'success' },
  snapshotting: { variant: 'subtle', busy: true },
  abi_mismatch: { variant: 'conflict' },
  failed: { variant: 'conflict' },
}

// SandboxPhaseBadge shows the sandbox's phase as the bar's state chip, drawn
// as VmStateBadge draws a VM's.
function SandboxPhaseBadge({ phase }: { phase: SandboxViewerPhase }) {
  const { variant, busy } = phaseBadge[phase]
  return (
    <Badge variant={variant} data-testid="sandbox-phase-badge">
      <span
        aria-hidden
        // Below 28rem the bar's presses leave the chip only its word.
        className={cn(
          '@pane-md:block hidden size-1.5 rounded-full bg-current',
          busy && 'animate-pulse',
        )}
      />
      {phaseLabel(phase)}
    </Badge>
  )
}

// viewLabels names the views of a running sandbox in the bar's choice.
const viewLabels: Record<SandboxWorkspaceTab, string> = {
  screen: 'Screen',
  terminal: 'Terminal',
  files: 'Files',
  checkpoints: 'Checkpoints',
}

// isRunning reports whether the phase shows the running workspace and its
// views.
function isRunning(phase: SandboxViewerPhase): boolean {
  return (
    phase === 'running_watch' ||
    phase === 'running_control' ||
    phase === 'snapshotting'
  )
}

// barActions lists the presses shownActions allows, in the bar's order: the
// phase's primary press first, Stop or Cancel last. The fold points keep the
// title's floor beside the state chip, the views and Details: a running
// sandbox folds Save checkpoint and Stop at md and Restore into More.
function barActions(
  state: SandboxViewerState,
  onAction: (action: SandboxViewerActionId) => void,
): ViewerBarAction[] {
  const shown = shownActions(state)
  const running = isRunning(state.phase)
  const all: (ViewerBarAction & { action: SandboxViewerActionId })[] = [
    {
      action: 'boot',
      id: 'boot',
      label: 'Boot',
      icon: <LuPlay />,
      variant: 'primary',
      onClick: () => onAction('boot'),
    },
    {
      action: 'cold_boot_disk',
      id: 'cold-boot-disk',
      label: 'Boot from disk',
      icon: <LuPlay />,
      variant: 'primary',
      onClick: () => onAction('cold_boot_disk'),
    },
    {
      action: 'take_control',
      id: 'take-control',
      label: 'Take control',
      icon: <LuMousePointerClick />,
      variant: 'primary',
      onClick: () => onAction('take_control'),
    },
    {
      action: 'release_control',
      id: 'release-control',
      label: 'Release control',
      icon: <LuX />,
      onClick: () => onAction('release_control'),
    },
    {
      action: 'snapshot',
      id: 'snapshot',
      label: 'Save checkpoint',
      icon: <LuCamera />,
      fold: 'md',
      onClick: () => onAction('snapshot'),
    },
    {
      action: 'restore',
      id: 'restore',
      label: 'Restore',
      icon: <LuRotateCcw />,
      fold: running ? 'menu' : 'xs',
      onClick: () => onAction('restore'),
    },
    {
      action: 'cancel',
      id: 'cancel',
      label: 'Cancel',
      icon: <LuX />,
      onClick: () => onAction('cancel'),
    },
    {
      action: 'stop',
      id: 'stop',
      label: 'Stop',
      icon: <LuSquare />,
      // A running bar holds the view press and Take control below 28rem, so
      // Stop moves into More there; while booting it is the only press.
      fold: running ? 'md' : undefined,
      onClick: () => onAction('stop'),
    },
  ]
  return all
    .filter((a) => shown.has(a.action))
    .map(({ action: _action, ...press }) => press)
}

/**
 * SandboxViewerBody renders the spacewave/sandbox ObjectViewer in its viewer
 * pane: the ViewerBar with the phase, the presses SandboxViewerScreen.tla
 * shows, the views of a running sandbox and its facts in Details, then the
 * notices and the phase's body.
 */
export function SandboxViewerBody({
  state,
  metadata,
  frameSource,
  stageSlot,
  terminalSlot,
  actionError,
  onAction,
  onOpenMount,
  onSelectTab,
  onDismissChangedElsewhere,
  onDismissActionError,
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

  const title = metadata.name || 'Sandbox'
  if (state.deleted) {
    return (
      <div
        data-testid="sandbox-viewer-root"
        data-phase="deleted"
        className="bg-background-primary text-foreground flex h-full w-full min-w-0 flex-col overflow-hidden"
      >
        <ViewerBar icon={<LuBox />} title={title} />
        <ViewerStatus
          state="empty"
          icon={<LuTrash2 />}
          message="Someone else deleted this sandbox. Close this tab to continue."
        />
      </div>
    )
  }

  const backendLabel = state.backendId || metadata.backendId || 'auto'
  // A placed sandbox whose Device has no label reads as an unnamed Device.
  const deviceLabel =
    metadata.deviceLabel || (state.deviceKey ? unnamedDevice : '')
  const checkpointList = state.checkpointKeys
  const activeCheckpoint = state.activeCheckpointKey
  const activeIndex = checkpointList.indexOf(activeCheckpoint)
  const activeName = activeCheckpoint
    ? checkpointName(metadata.checkpoints[activeCheckpoint], activeIndex)
    : ''

  const factProps = {
    metadata,
    backendLabel,
    deviceLabel,
    activeName,
  }
  const facts = <SandboxFacts {...factProps} />
  // Details alone carries the Device and checkpoint keys, for copy.
  const detailFacts = (
    <SandboxFacts
      {...factProps}
      deviceKey={state.deviceKey}
      checkpointKey={activeCheckpoint}
    />
  )
  const choice: ViewerBarChoice | undefined = isRunning(state.phase)
    ? {
        label: 'View',
        options: workspaceViews(state).map((id) => ({
          id,
          label: viewLabels[id],
        })),
        value: state.activeTab,
        unfold: '4xl',
        onChange: (id) => onSelectTab(id as SandboxWorkspaceTab),
      }
    : undefined

  return (
    <div
      data-testid="sandbox-viewer-root"
      data-phase={state.phase}
      data-human-input={state.humanInput ? 'true' : 'false'}
      className="bg-background-primary text-foreground flex h-full w-full min-w-0 flex-col overflow-hidden"
    >
      <ViewerBar
        icon={<LuBox />}
        title={title}
        tone={state.phase === 'failed' ? 'alert' : undefined}
        state={<SandboxPhaseBadge phase={state.phase} />}
        // While running, the views and presses fill the bar, so the backend
        // and isolation move to Details alone.
        description={
          choice ? undefined : `${backendLabel} · ${metadata.isolationFloor}`
        }
        choice={choice}
        actions={barActions(state, onAction)}
        details={{ label: 'Sandbox', facts: detailFacts }}
      />

      <SandboxNotices
        state={state}
        actionError={actionError}
        onDismissChangedElsewhere={onDismissChangedElsewhere}
        onDismissActionError={onDismissActionError}
      />

      <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-auto">
        <SandboxPhaseContent
          state={state}
          metadata={metadata}
          facts={facts}
          backendLabel={backendLabel}
          deviceLabel={deviceLabel}
          checkpointList={checkpointList}
          activeCheckpoint={activeCheckpoint}
          activeName={activeName}
          frameSource={frameSource}
          stageSlot={stageSlot}
          terminalSlot={terminalSlot}
          onAction={onAction}
          onOpenMount={onOpenMount}
        />
      </div>
    </div>
  )
}

// SandboxNotices draws the rows under the bar: another writer's change, a
// failed write, a checkpoint being saved, and the control takeover.
function SandboxNotices({
  state,
  actionError,
  onDismissChangedElsewhere,
  onDismissActionError,
}: {
  state: SandboxViewerState
  actionError?: string
  onDismissChangedElsewhere: () => void
  onDismissActionError?: () => void
}) {
  return (
    <>
      {state.changedElsewhere && (
        <div
          data-testid="sandbox-changed-elsewhere"
          role="status"
          className={cn(noticeRow, 'text-foreground-alt')}
        >
          <span aria-hidden className={noticeMark}>
            <LuRefreshCw />
          </span>
          <span className="@pane-cramped:truncate min-w-0 flex-1">
            Someone else changed this sandbox. This is its latest state.
          </span>
          <Button size="xs" variant="ghost" onClick={onDismissChangedElsewhere}>
            Dismiss
          </Button>
        </div>
      )}

      {actionError && (
        <ViewerStatus
          state="failed"
          message={`Could not change the sandbox: ${actionError}`}
          retry={onDismissActionError}
          retryLabel="Dismiss"
        />
      )}

      {state.phase === 'snapshotting' && (
        <div
          data-testid="sandbox-snapshotting-banner"
          role="status"
          className={cn(noticeRow, 'text-foreground-alt')}
        >
          <span aria-hidden className={noticeMark}>
            <Spinner size="sm" />
          </span>
          <span className="min-w-0 flex-1 truncate">Saving a checkpoint…</span>
        </div>
      )}

      {state.phase === 'running_control' && (
        <div
          data-testid="sandbox-control-banner"
          role="status"
          className={cn(noticeRow, 'bg-brand/8 text-foreground')}
        >
          <span aria-hidden className={cn(noticeMark, 'text-brand')}>
            <LuMousePointerClick />
          </span>
          <span className="@pane-cramped:truncate min-w-0 flex-1">
            Your keyboard and pointer control the sandbox. Press Esc to release
            them.
          </span>
        </div>
      )}
    </>
  )
}

// noticeRow is one notice under the bar, a fact row tall and inset as the
// bar, as ViewerStatus draws its rows.
const noticeRow =
  'viewer-inset-x min-h-viewer-fact-row border-foreground/8 flex shrink-0 items-center gap-2 border-b py-0.5 text-xs'

// noticeMark is the notice's icon column, the bar's icon column.
const noticeMark = 'flex shrink-0 [&_svg]:size-3.5'

// SandboxFacts lists the sandbox's facts as FactRows, for Details and the
// stopped sandbox's body. The Device and checkpoint read by name; Details
// passes their keys, which follow as copyable rows.
function SandboxFacts({
  metadata,
  backendLabel,
  deviceLabel,
  activeName,
  deviceKey,
  checkpointKey,
}: {
  metadata: SandboxFixtureMetadata
  backendLabel: string
  deviceLabel: string
  activeName: string
  deviceKey?: string
  checkpointKey?: string
}) {
  const resources = [
    formatCpu(metadata.milliCpu),
    formatMemory(metadata.memoryBytes),
    ...(metadata.gpuCards > 0 ? [`${metadata.gpuCards} GPU`] : []),
  ].join(', ')
  return (
    <>
      <FactRow label="Backend" value={backendLabel} kind="text" />
      <FactRow
        label="Isolation"
        value={metadata.isolationFloor}
        kind="text"
        control={null}
      />
      <FactRow label="Resources" value={resources} kind="text" control={null} />
      <FactRow
        label="Network"
        value={metadata.networkMode}
        kind="text"
        control={null}
      />
      <FactRow
        label="Device"
        value={deviceLabel || 'None yet'}
        kind="text"
        control={null}
      />
      {activeName ? (
        <FactRow
          label="Checkpoint"
          value={activeName}
          kind="text"
          control={null}
        />
      ) : null}
      {deviceKey ? <FactRow label="Device key" value={deviceKey} /> : null}
      {checkpointKey ? (
        <FactRow label="Checkpoint key" value={checkpointKey} />
      ) : null}
    </>
  )
}

function SandboxPhaseContent({
  state,
  metadata,
  facts,
  backendLabel,
  deviceLabel,
  checkpointList,
  activeCheckpoint,
  activeName,
  frameSource,
  stageSlot,
  terminalSlot,
  onAction,
  onOpenMount,
}: {
  state: SandboxViewerState
  metadata: SandboxFixtureMetadata
  facts: ReactNode
  backendLabel: string
  deviceLabel: string
  checkpointList: string[]
  activeCheckpoint: string
  activeName: string
  frameSource?: FrameSource
  stageSlot?: ReactNode
  terminalSlot?: ReactNode
  onAction: SandboxViewerBodyProps['onAction']
  onOpenMount?: (source: string) => void
}) {
  switch (state.phase) {
    case 'dormant':
      return (
        <div data-testid="sandbox-dormant-card" className="flex flex-col">
          <ViewerStatus
            state="empty"
            message={
              state.hasCheckpoint
                ? 'This sandbox is stopped. Press Restore to resume from its checkpoint, or Boot to start fresh.'
                : 'This sandbox is stopped. Press Boot to start it.'
            }
          />
          <div className="viewer-inset-x">
            <FactList>{facts}</FactList>
          </div>
          <MountList mounts={metadata.mounts} onOpen={onOpenMount} />
        </div>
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
    case 'abi_mismatch': {
      // The notice always says what happened and what to press, with the
      // backend's own words, when it gave any, inside it so they wrap.
      const reason = state.errorMessage || metadata.errorMessage
      return (
        <div data-testid="sandbox-abi-mismatch-view" className="flex flex-col">
          <ViewerStatus
            state="failed"
            message={`This checkpoint was saved by another backend version, so its memory cannot be restored${reason ? ` (${reason})` : ''}. Press Boot from disk to keep its files and start fresh, or Cancel to leave the sandbox stopped.`}
          />
          <div className="viewer-inset-x">
            <FactList>
              {activeName ? (
                <FactRow
                  label="Checkpoint"
                  value={activeName}
                  kind="text"
                  control={null}
                />
              ) : null}
            </FactList>
          </div>
        </div>
      )
    }
    case 'failed':
      return (
        <SandboxCrashView
          metadata={metadata}
          errorMessage={state.errorMessage}
          canRestore={shownActions(state).has('restore')}
        />
      )
    case 'running_watch':
    case 'running_control':
    case 'snapshotting':
      return (
        <SandboxWorkspaceTabPanel
          state={state}
          metadata={metadata}
          deviceLabel={deviceLabel}
          checkpointList={checkpointList}
          activeCheckpoint={activeCheckpoint}
          frameSource={frameSource}
          stageSlot={stageSlot}
          terminalSlot={terminalSlot}
          onAction={onAction}
          onOpenMount={onOpenMount}
        />
      )
  }
}

// SandboxProgressView centers the wait for a Device or a boot in the body,
// as FrameObjectBody centers an offline Device.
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
  const gpu = metadata.gpuCards > 0 ? ` and ${metadata.gpuCards} GPU` : ''
  return (
    <div
      data-testid="sandbox-progress-view"
      className="viewer-inset flex min-h-0 flex-1 items-center justify-center"
    >
      <LoadingCard
        className="w-full max-w-sm"
        view={
          phase === 'waiting_device'
            ? {
                state: 'loading',
                title: 'Waiting for a Device that can run this sandbox',
                detail: `It needs a Device with ${metadata.isolationFloor} isolation${gpu}. It never runs with weaker isolation.`,
              }
            : {
                state: 'active',
                title: deviceLabel
                  ? `Booting on ${deviceLabel === unnamedDevice ? 'an unnamed Device' : deviceLabel}`
                  : `Booting the ${backendLabel} sandbox`,
                detail: 'Preparing the root filesystem and the display.',
              }
        }
      />
    </div>
  )
}

// SandboxCrashView says why the sandbox stopped, then keeps its last picture
// and serial log, as CrashViewKeepsArtifacts in the spec requires.
function SandboxCrashView({
  metadata,
  errorMessage,
  canRestore,
}: {
  metadata: SandboxFixtureMetadata
  errorMessage: string
  // canRestore is whether the bar offers Restore, so the message names it.
  canRestore: boolean
}) {
  const reason = errorMessage || metadata.errorMessage
  const next = canRestore
    ? 'Press Boot to start it again, or Restore to resume from its checkpoint.'
    : 'Press Boot to start it again.'

  return (
    <div
      data-testid="sandbox-crash-view"
      className="flex min-h-0 flex-1 flex-col"
    >
      <ViewerStatus
        state="failed"
        message={
          reason
            ? `The sandbox stopped: ${reason}. ${next}`
            : `The sandbox stopped. ${next}`
        }
      />
      <div data-testid="sandbox-crash-last-frame" className="viewer-inset-x">
        <FactList>
          <FactRow
            label="Last picture"
            value={metadata.lastFrameLabel || 'Not captured'}
            kind="text"
            control={null}
          />
        </FactList>
      </div>
      <section
        data-testid="sandbox-crash-logs"
        className="flex min-h-0 flex-1 flex-col"
      >
        <h3 className="viewer-inset-x h-viewer-row text-foreground-alt flex shrink-0 items-center text-xs font-medium select-none">
          Serial log
        </h3>
        <pre className="viewer-inset-x text-foreground-alt min-h-24 flex-1 overflow-auto pb-2 font-mono text-xs leading-relaxed break-words whitespace-pre-wrap">
          {metadata.crashLogText ||
            'The sandbox wrote no serial output before it stopped.'}
        </pre>
      </section>
    </div>
  )
}

function SandboxWorkspaceTabPanel({
  state,
  metadata,
  deviceLabel,
  checkpointList,
  activeCheckpoint,
  frameSource,
  stageSlot,
  terminalSlot,
  onAction,
  onOpenMount,
}: {
  state: SandboxViewerState
  metadata: SandboxFixtureMetadata
  deviceLabel: string
  checkpointList: string[]
  activeCheckpoint: string
  frameSource?: FrameSource
  stageSlot?: ReactNode
  terminalSlot?: ReactNode
  onAction: SandboxViewerBodyProps['onAction']
  onOpenMount?: (source: string) => void
}) {
  switch (state.activeTab) {
    case 'screen':
      return (
        <div
          data-testid="sandbox-screen-stage"
          className="flex min-h-0 flex-1 flex-col"
        >
          {stageSlot ??
            (frameSource ? (
              <FrameView
                source={frameSource}
                label={`${metadata.name || 'Sandbox'} screen`}
                device={deviceLabel}
              />
            ) : (
              <FrameView label={`${metadata.name || 'Sandbox'} screen`} />
            ))}
        </div>
      )
    case 'terminal':
      return (
        <TerminalPanel
          lines={metadata.terminalLines}
          hasDisplay={state.hasDisplay}
          slot={terminalSlot}
        />
      )
    case 'files':
      return (
        <div data-testid="sandbox-files-panel" className="flex flex-col">
          {metadata.mounts.length === 0 ? (
            <ViewerStatus
              state="empty"
              message="No Space folders are mounted in this sandbox."
            />
          ) : (
            <MountList mounts={metadata.mounts} onOpen={onOpenMount} />
          )}
        </div>
      )
    case 'checkpoints':
      return (
        <CheckpointsPanel
          keys={checkpointList}
          active={activeCheckpoint}
          info={metadata.checkpoints}
          canRestore={shownActions(state).has('restore')}
          onRestore={(key) => onAction('restore', key)}
        />
      )
  }
}

// TerminalPanel is the Terminal view: the attached terminal, the fixture's
// lines, or why there is none and which view to use instead.
function TerminalPanel({
  lines,
  hasDisplay,
  slot,
}: {
  lines: string[]
  hasDisplay: boolean
  slot?: ReactNode
}) {
  return (
    <div
      data-testid="sandbox-terminal-panel"
      className="flex min-h-0 flex-1 flex-col"
    >
      {slot ??
        (lines.length > 0 ? (
          <pre className="viewer-inset text-foreground min-h-0 flex-1 overflow-auto font-mono text-xs leading-relaxed break-words whitespace-pre-wrap">
            {lines.join('\n')}
          </pre>
        ) : (
          <ViewerStatus
            state="empty"
            message={
              hasDisplay
                ? 'This sandbox has no terminal attached. Use the Screen view to work in it.'
                : 'This sandbox has no terminal attached. Use the Files view to see its files.'
            }
          />
        ))}
    </div>
  )
}

// CheckpointsPanel is the Checkpoints view: each checkpoint by name, oldest
// first, each with Restore while the bar offers it.
function CheckpointsPanel({
  keys,
  active,
  info,
  canRestore,
  onRestore,
}: {
  keys: string[]
  active: string
  info: Record<string, SandboxCheckpointInfo>
  canRestore: boolean
  onRestore: (key: string) => void
}) {
  if (keys.length === 0) {
    return (
      <div data-testid="sandbox-checkpoints-panel" className="flex flex-col">
        <ViewerStatus
          state="empty"
          message="No checkpoints yet. Press Save checkpoint to save the sandbox's files and memory."
        />
      </div>
    )
  }
  return (
    <div data-testid="sandbox-checkpoints-panel" className="flex flex-col">
      <div className="viewer-inset-x">
        <FactList>
          {keys.map((cp, i) => (
            <CheckpointRow
              key={cp}
              name={checkpointName(info[cp], i, '')}
              info={info[cp]}
              active={cp === active}
              canRestore={canRestore}
              onRestore={() => onRestore(cp)}
            />
          ))}
        </FactList>
      </div>
    </div>
  )
}

// CheckpointRow is one checkpoint as a fact: Current for the one the sandbox
// resumes from, Crash for one saved when it failed, by its name, with the
// time under a labelled one. Every row offers Restore, which resumes that
// checkpoint.
function CheckpointRow({
  name,
  info,
  active,
  canRestore,
  onRestore,
}: {
  name: string
  info?: SandboxCheckpointInfo
  active: boolean
  canRestore: boolean
  onRestore: () => void
}) {
  return (
    <FactRow
      label={active ? 'Current' : info?.crash ? 'Crash' : 'Saved'}
      value={name}
      kind="text"
      sub={
        info?.label && info.createdAt
          ? savedAt.format(info.createdAt)
          : undefined
      }
      control={
        canRestore ? (
          <Button size="xs" variant="ghost" onClick={onRestore}>
            <LuRotateCcw aria-hidden className="size-3 shrink-0" />
            Restore
          </Button>
        ) : null
      }
    />
  )
}

// MountList lists the Space folders mounted in the sandbox as facts: the
// access as the label, the path inside the sandbox as the value and the
// Space source under it. With onOpen, a UnixFS mount offers Open, which shows
// its files in the Space's file viewer.
function MountList({
  mounts,
  onOpen,
}: {
  mounts: SandboxFixtureMetadata['mounts']
  onOpen?: (source: string) => void
}) {
  if (mounts.length === 0) return null
  return (
    <section className="flex flex-col">
      <h3 className="viewer-inset-x h-viewer-row text-foreground-alt flex items-center text-xs font-medium select-none">
        Mounted folders
      </h3>
      <div className="viewer-inset-x">
        <FactList>
          {mounts.map((mount) => (
            <FactRow
              key={`${mount.target}-${mount.source}`}
              label={mount.readOnly ? 'Read-only' : 'Writable'}
              value={mount.target}
              sub={`${mount.source} (${mount.kind})`}
              control={
                onOpen && mount.kind === 'unixfs' ? (
                  <Button
                    size="xs"
                    variant="ghost"
                    onClick={() => onOpen(mount.source)}
                  >
                    <LuFolderOpen aria-hidden className="size-3 shrink-0" />
                    Open
                  </Button>
                ) : undefined
              }
            />
          ))}
        </FactList>
      </div>
    </section>
  )
}
