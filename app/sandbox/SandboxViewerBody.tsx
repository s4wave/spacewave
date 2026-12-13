import { useEffect, type ReactNode } from 'react'
import {
  LuBan,
  LuCircleAlert,
  LuBox,
  LuCamera,
  LuCircleStop,
  LuFolderOpen,
  LuHardDrive,
  LuKeyboardOff,
  LuMonitorOff,
  LuMousePointerBan,
  LuMousePointerClick,
  LuPlay,
  LuRefreshCw,
  LuRotateCcw,
  LuScrollText,
  LuTrash2,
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
  type SandboxActionError,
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
  // actionError is the last press whose change failed, named in its notice.
  actionError?: SandboxActionError
  // onAction runs a press; Restore on a checkpoint row passes its key.
  onAction: (action: SandboxViewerActionId, checkpointKey?: string) => void
  // onOpenMount opens a UnixFS mount's source in the Space's file viewer.
  // Unset where no Space is open, such as a fixture page.
  onOpenMount?: (source: string) => void
  onSelectTab: (tab: SandboxWorkspaceTab) => void
  onDismissChangedElsewhere: () => void
  // onDismissActionError clears actionError.
  onDismissActionError?: () => void
  // onRetryAction runs the failed press of actionError again.
  onRetryAction?: () => void
  // onClose closes the tab that shows the viewer. Unset where the viewer is
  // not in a closable tab.
  onClose?: () => void
}

// backendNames names each backend id in the owner's words.
const backendNames: Record<string, string> = {
  bwrap: 'Process sandbox',
  's4fs-ns': 'Linux container',
  docker: 'Docker container',
  'kvm-qemu': 'Virtual machine',
  'wasm-vm': 'WebAssembly sandbox',
  auto: 'Automatic',
}

// backendName names a backend id in the owner's words, or the id itself when
// it is not a known backend.
function backendName(id: string): string {
  return backendNames[id] ?? id
}

// inSentence lowers the first letter of a label for use mid-sentence, keeping
// a proper name such as WebAssembly.
function inSentence(label: string): string {
  if (label.startsWith('WebAssembly')) return label
  return label.charAt(0).toLowerCase() + label.slice(1)
}

// actionFailures names each press in a failed change's notice.
const actionFailures: Record<SandboxViewerActionId, string> = {
  boot: 'Could not boot the sandbox',
  restore: 'Could not restore the checkpoint',
  cancel: 'Could not cancel the boot',
  stop: 'Could not stop the sandbox',
  take_control: 'Could not take control',
  release_control: 'Could not release control',
  snapshot: 'Could not save a checkpoint',
  cold_boot_disk: 'Could not boot from disk',
}

// mountKindNames names each mount kind in the owner's words.
const mountKindNames: Record<string, string> = {
  unixfs: 'Space folder',
  tmpfs: 'Temporary folder',
  'host-bind': 'Device folder',
}

// mountSource is the line under a mount: its source once and what kind of
// folder it is.
function mountSource(mount: { source: string; kind: string }): string {
  const kind = mountKindNames[mount.kind] ?? mount.kind
  return mount.source ? `${mount.source} · ${kind}` : kind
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
      icon: <LuHardDrive />,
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
      icon: <LuMousePointerBan />,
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
      icon: <LuBan />,
      onClick: () => onAction('cancel'),
    },
    {
      action: 'stop',
      id: 'stop',
      label: 'Stop',
      icon: <LuCircleStop />,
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
  onRetryAction,
  onClose,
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
    return <SandboxDeletedView title={title} onClose={onClose} />
  }

  const backendLabel = backendName(
    state.backendId || metadata.backendId || 'auto',
  )
  const description = barDescription(backendLabel, metadata.isolationFloor)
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
    hasDisplay: state.hasDisplay,
  }
  const facts = <SandboxFacts {...factProps} />
  // Details alone carries the Device and checkpoint keys, for copy, and the
  // backend's own words for a checkpoint it cannot resume.
  const detailFacts = (
    <SandboxFacts
      {...factProps}
      deviceKey={state.deviceKey}
      checkpointKey={activeCheckpoint}
      reason={
        state.phase === 'abi_mismatch'
          ? state.errorMessage || metadata.errorMessage
          : undefined
      }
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
        description={choice ? undefined : description}
        choice={choice}
        actions={barActions(state, onAction)}
        details={{ label: 'Sandbox', facts: detailFacts }}
      />

      <SandboxNotices
        state={state}
        actionError={actionError}
        onDismissChangedElsewhere={onDismissChangedElsewhere}
        onDismissActionError={onDismissActionError}
        onRetryAction={onRetryAction}
      />

      <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-auto">
        <SandboxPhaseContent
          state={state}
          metadata={metadata}
          facts={facts}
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

// barDescription is the bar's line for a stopped sandbox: the backend, then
// its isolation when that says more than the backend's name.
function barDescription(backendLabel: string, isolation: string): string {
  if (!isolation || isolation === 'Default' || isolation === backendLabel) {
    return backendLabel
  }
  return `${backendLabel} · ${isolation} isolation`
}

// SandboxDeletedView is the viewer of a deleted sandbox: its bar and a notice
// that offers Close when the viewer's tab can be closed.
function SandboxDeletedView({
  title,
  onClose,
}: {
  title: string
  onClose?: () => void
}) {
  return (
    <div
      data-testid="sandbox-viewer-root"
      data-phase="deleted"
      className="bg-background-primary text-foreground flex h-full w-full min-w-0 flex-col overflow-hidden"
    >
      <ViewerBar icon={<LuBox />} title={title} />
      <NoticeRow
        testId="sandbox-deleted-notice"
        role="status"
        icon={<LuTrash2 />}
        actions={
          onClose ? (
            <Button size="xs" variant="outline" onClick={onClose}>
              Close
            </Button>
          ) : null
        }
      >
        {onClose
          ? 'This sandbox was deleted.'
          : 'This sandbox was deleted. Close this tab to continue.'}
      </NoticeRow>
    </div>
  )
}

// SandboxNotices draws the rows under the bar: another Device's change, a
// failed change, a checkpoint being saved, the control takeover, and a
// running sandbox without a screen.
function SandboxNotices({
  state,
  actionError,
  onDismissChangedElsewhere,
  onDismissActionError,
  onRetryAction,
}: {
  state: SandboxViewerState
  actionError?: SandboxActionError
  onDismissChangedElsewhere: () => void
  onDismissActionError?: () => void
  onRetryAction?: () => void
}) {
  return (
    <>
      {state.changedElsewhere && (
        <NoticeRow
          testId="sandbox-changed-elsewhere"
          role="status"
          icon={<LuRefreshCw />}
          actions={
            <Button
              size="xs"
              variant="outline"
              onClick={onDismissChangedElsewhere}
            >
              Dismiss
            </Button>
          }
        >
          Another Device changed this sandbox. This is its latest state.
        </NoticeRow>
      )}

      {actionError && (
        <NoticeRow
          testId="sandbox-action-error"
          role="alert"
          tone="alert"
          actions={
            <>
              {onRetryAction ? (
                <Button size="xs" variant="outline" onClick={onRetryAction}>
                  Retry
                </Button>
              ) : null}
              {onDismissActionError ? (
                <Button
                  size="xs"
                  variant="outline"
                  onClick={onDismissActionError}
                >
                  Dismiss
                </Button>
              ) : null}
            </>
          }
        >
          {`${actionFailures[actionError.action]}: ${actionError.message}`}
        </NoticeRow>
      )}

      {state.phase === 'snapshotting' && (
        <NoticeRow
          testId="sandbox-snapshotting-banner"
          role="status"
          icon={<Spinner size="sm" />}
        >
          Saving a checkpoint of the sandbox's files and memory…
        </NoticeRow>
      )}

      {state.phase === 'running_control' && (
        <NoticeRow
          testId="sandbox-control-banner"
          role="status"
          tone="brand"
          icon={<LuMousePointerClick />}
        >
          Your keyboard and pointer control the sandbox. Press Esc to release
          them.
        </NoticeRow>
      )}

      {isRunning(state.phase) && !state.hasDisplay && (
        <NoticeRow
          testId="sandbox-no-display"
          role="status"
          icon={<LuMonitorOff />}
        >
          This sandbox has no screen. Use the Terminal and Files views to work
          in it.
        </NoticeRow>
      )}
    </>
  )
}

// noticeTones fills a notice row: neutral for news, alert for a failure, and
// brand while the owner's input drives the sandbox. The icon takes the
// tone's colour.
const noticeTones = {
  neutral: { row: 'bg-foreground/4', mark: 'text-foreground-alt' },
  alert: { row: 'bg-destructive/6', mark: 'text-destructive' },
  brand: { row: 'bg-brand/8', mark: 'text-brand' },
} as const

// NoticeRow is one notice under the bar or atop the body, drawn as
// ViewerStatus draws a failure: a fact row tall, inset as the bar, filled
// and ruled below, its text a prose measure wide, and its presses at the
// row's right edge.
function NoticeRow({
  testId,
  role,
  tone = 'neutral',
  icon,
  actions,
  children,
}: {
  testId?: string
  role?: 'status' | 'alert'
  tone?: keyof typeof noticeTones
  icon?: ReactNode
  actions?: ReactNode
  children: ReactNode
}) {
  const t = noticeTones[tone]
  return (
    <div
      data-testid={testId}
      role={role}
      className={cn(
        'viewer-inset-x min-h-viewer-fact-row border-foreground/8 text-foreground flex shrink-0 items-center gap-2 border-b py-1 text-xs',
        t.row,
      )}
    >
      <span
        aria-hidden
        className={cn('flex shrink-0 [&_svg]:size-3.5', t.mark)}
      >
        {icon ?? (tone === 'alert' ? <LuCircleAlert /> : null)}
      </span>
      <span className="max-w-prose min-w-0 flex-1 leading-snug break-words">
        {children}
      </span>
      {actions ? (
        <span className="ml-auto flex shrink-0 items-center gap-1">
          {actions}
        </span>
      ) : null}
    </div>
  )
}

// sectionHeading heads a section of the body, set apart from the fact rows
// above it by a rule and from their labels by its icon and colour.
const sectionHeading =
  'viewer-inset-x h-viewer-row text-foreground border-foreground/8 mt-1 flex shrink-0 items-center gap-1.5 border-t text-xs font-medium select-none [&_svg]:size-3.5 [&_svg]:shrink-0'

// SandboxFacts lists the sandbox's facts as FactRows, for Details and the
// stopped sandbox's body. The Device and checkpoint read by name; Details
// passes their keys, which follow as copyable rows.
function SandboxFacts({
  metadata,
  backendLabel,
  deviceLabel,
  activeName,
  hasDisplay,
  deviceKey,
  checkpointKey,
  reason,
}: {
  metadata: SandboxFixtureMetadata
  backendLabel: string
  deviceLabel: string
  activeName: string
  // hasDisplay false adds a Screen row that says the sandbox has none.
  hasDisplay: boolean
  deviceKey?: string
  checkpointKey?: string
  // reason is the backend's own words for why the sandbox cannot resume.
  reason?: string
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
      {hasDisplay ? null : (
        <FactRow label="Screen" value="None" kind="text" control={null} />
      )}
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
      {reason ? (
        <FactRow label="Reason" value={reason} kind="text" control={null} />
      ) : null}
    </>
  )
}

function SandboxPhaseContent({
  state,
  metadata,
  facts,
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
          <NoticeRow testId="sandbox-dormant-notice" icon={<LuCircleStop />}>
            {state.hasCheckpoint
              ? 'This sandbox is stopped. Press Restore to resume from its checkpoint, or Boot to start fresh.'
              : 'This sandbox is stopped. Press Boot to start it.'}
          </NoticeRow>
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
          deviceLabel={deviceLabel}
          hasDisplay={state.hasDisplay}
        />
      )
    case 'abi_mismatch': {
      // The notice says what happened and what to press; the backend's own
      // words for it stay in Details.
      return (
        <div data-testid="sandbox-abi-mismatch-view" className="flex flex-col">
          <ViewerStatus
            state="failed"
            message="This checkpoint was saved by an older version of the sandbox software, so its memory cannot be restored. Press Boot from disk to keep its files and start fresh, or Cancel to leave the sandbox stopped."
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
  deviceLabel,
  hasDisplay,
}: {
  phase: 'waiting_device' | 'booting'
  metadata: SandboxFixtureMetadata
  deviceLabel: string
  hasDisplay: boolean
}) {
  const gpu = metadata.gpuCards > 0 ? `${metadata.gpuCards} GPU` : ''
  const floor = metadata.isolationFloor
  // The wait names the isolation the Device must give, when the sandbox asks
  // for one, and the GPUs it must have.
  const needs =
    floor && floor !== 'Default'
      ? `It needs a Device with ${inSentence(floor)} isolation${gpu ? ` and ${gpu}` : ''}. It never runs with weaker isolation.`
      : `It needs a free Device${gpu ? ` with ${gpu}` : ''}.`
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
                detail: needs,
              }
            : {
                state: 'active',
                title: deviceLabel
                  ? `Booting on ${deviceLabel === unnamedDevice ? 'an unnamed Device' : deviceLabel}`
                  : 'Booting the sandbox',
                detail: hasDisplay
                  ? 'Starting its system and its screen.'
                  : 'Starting its system.',
              }
        }
      />
    </div>
  )
}

// SandboxCrashView says why the sandbox stopped, then keeps its last picture
// and system log, as CrashViewKeepsArtifacts in the spec requires. The log
// keeps each line whole and scrolls sideways, so a narrow pane never breaks a
// line inside a word.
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
        className="flex min-h-0 min-w-0 flex-1 flex-col"
      >
        <h3 className={sectionHeading}>
          <LuScrollText aria-hidden />
          System log
        </h3>
        <pre className="viewer-inset-x text-foreground-alt min-h-24 min-w-0 flex-1 overflow-auto pb-2 font-mono text-xs leading-relaxed whitespace-pre">
          {metadata.crashLogText ||
            'The sandbox wrote nothing to its log before it stopped.'}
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

// TerminalPanel is the Terminal view: the attached terminal, or the
// fixture's lines over a cue saying where typing goes, or why there is none
// and which view to use instead.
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
          <>
            <pre className="viewer-inset text-foreground min-h-0 flex-1 overflow-auto font-mono text-xs leading-relaxed break-words whitespace-pre-wrap">
              {lines.join('\n')}
            </pre>
            <p
              data-testid="sandbox-terminal-input-cue"
              className="viewer-inset-x min-h-viewer-fact-row border-foreground/8 text-foreground-alt flex shrink-0 items-center gap-2 border-t py-1 text-xs leading-snug"
            >
              <LuKeyboardOff aria-hidden className="size-3.5 shrink-0" />
              <span className="max-w-prose min-w-0 flex-1">
                {hasDisplay
                  ? 'This view shows output only. To type, take control in the Screen view.'
                  : 'This view shows output only. Typing here is not available yet.'}
              </span>
            </p>
          </>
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
// first, each but the current one with Restore while the bar offers it, under
// a line saying a restore replaces the running sandbox.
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
      {canRestore ? (
        <p
          data-testid="sandbox-restore-note"
          className="viewer-inset-x min-h-viewer-fact-row text-foreground-alt flex items-center py-1 text-xs leading-snug"
        >
          <span className="max-w-prose">
            Restoring a checkpoint replaces the running sandbox. Anything not
            saved in a checkpoint is lost.
          </span>
        </p>
      ) : null}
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
// time under a labelled one. Every row but Current offers Restore, which
// resumes that checkpoint.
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
        canRestore && !active ? (
          <Button size="xs" variant="ghost" onClick={onRestore}>
            <LuRotateCcw aria-hidden className="size-3 shrink-0" />
            Restore
          </Button>
        ) : null
      }
    />
  )
}

// MountList lists the Space folders mounted in the sandbox as facts under a
// section heading: the access as the label, the path inside the sandbox as
// the value and the source and kind of folder under it. With onOpen, a UnixFS mount offers Open, which shows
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
      <h3 className={sectionHeading}>
        <LuFolderOpen aria-hidden />
        Mounted folders
      </h3>
      <div className="viewer-inset-x">
        <FactList>
          {mounts.map((mount) => (
            <FactRow
              key={`${mount.target}-${mount.source}`}
              label={mount.readOnly ? 'Read-only' : 'Writable'}
              value={mount.target}
              sub={mountSource(mount)}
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
