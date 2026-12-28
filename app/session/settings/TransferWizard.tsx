import { useCallback, useMemo, useState } from 'react'
import {
  LuArrowRight,
  LuCheck,
  LuCopy,
  LuMerge,
  LuMoveRight,
  LuRotateCw,
  LuSquare,
  LuSquareCheck,
  LuX,
} from 'react-icons/lu'

import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { cn } from '@s4wave/web/style/utils.js'
import { useNavigate } from '@s4wave/web/router/router-context.js'
import { useBottomBarSetOpenMenu } from '@s4wave/web/frame/bottom-bar-context.js'
import {
  SessionContext,
  useSessionIndex,
} from '@s4wave/web/contexts/resource-contexts.js'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { useSessionList } from '@s4wave/app/hooks/useSessionList.js'
import { useSessionMetadata } from '@s4wave/app/hooks/useSessionMetadata.js'
import {
  accountDescription,
  accountTitle,
} from '@s4wave/app/session/account-presentation.js'
import { RadioOption } from '@s4wave/web/ui/RadioOption.js'
import { TransferMode } from '@s4wave/core/provider/transfer/transfer.pb.js'
import { TransferPhase } from '@s4wave/core/provider/transfer/transfer.pb.js'
import type { SpaceSoListEntry } from '@s4wave/core/space/space.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import { usePromise } from '@s4wave/web/hooks/usePromise.js'

import { SettingsPage } from './SettingsPage.js'

// WizardStep defines the steps in the transfer wizard.
type WizardStep = 'select' | 'inventory' | 'progress' | 'complete'

// TransferRecovery is the transfer state recovered from a previous run.
interface TransferRecovery {
  sourceIdx: number | null
  targetIdx: number | null
  mode: TransferMode
  // started is true when a transfer is running or was resumed.
  started: boolean
  // error is why the interrupted transfer could not resume.
  error?: string
}

// loadTransferRecovery checks for an active transfer or checkpoint (crash
// recovery) and resumes a checkpointed transfer. It returns null when there is
// nothing to recover, and throws when the check fails. When the resume fails it
// clears the recovered selection and returns the error, so the wizard shows the
// failure without auto-retrying or leaving a mismatched session index selected.
async function loadTransferRecovery(
  session: Session,
  signal: AbortSignal,
): Promise<TransferRecovery | null> {
  const status = await session.getTransferStatus(signal)
  if (!status.active && !status.hasCheckpoint) return null

  const state = status.state
  const recovery: TransferRecovery = {
    sourceIdx: state?.sourceSessionIndex ?? null,
    targetIdx: state?.targetSessionIndex ?? null,
    mode: state?.mode ?? TransferMode.TransferMode_MERGE,
    started: status.active ?? false,
  }
  if (status.active) return recovery

  // The checkpoint exists: attempt a single resume. If the backend refuses
  // (for example, because a session index changed), clear the stale draft and
  // report the error instead of retrying.
  if (state?.sourceSessionIndex && state.targetSessionIndex && state.mode) {
    try {
      await session.startTransfer({
        sourceSessionIndex: state.sourceSessionIndex,
        targetSessionIndex: state.targetSessionIndex,
        mode: state.mode,
      })
      recovery.started = true
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err)
      recovery.error = `An unfinished transfer could not resume: ${message}`
      recovery.sourceIdx = null
      recovery.targetIdx = null
      recovery.mode = TransferMode.TransferMode_MIRROR
    }
  }
  return recovery
}

// TransferWizard renders the multi-step transfer wizard. It restarts the
// wizard from the recovered transfer state once the recovery check finishes.
// Until the check succeeds it offers no new transfer, which could run into an
// unfinished one.
export function TransferWizard() {
  const sessionResource = SessionContext.useContext()
  const session = useResourceValue(sessionResource)
  const [attempt, setAttempt] = useState(0)
  const {
    data: recovery,
    error,
    loading,
  } = usePromise(
    useCallback(
      (signal: AbortSignal) => {
        void attempt
        return session ? loadTransferRecovery(session, signal) : undefined
      },
      [session, attempt],
    ),
  )

  if (loading || error) {
    return (
      <TransferCheck
        error={error?.message}
        onRetry={() => setAttempt((n) => n + 1)}
      />
    )
  }
  return (
    <TransferWizardSteps
      key={recovery ? 'recovered' : 'fresh'}
      recovery={recovery ?? null}
    />
  )
}

// TransferCheck stands in for the wizard while Spacewave looks for an
// unfinished transfer, and reports when it could not look.
function TransferCheck({
  error,
  onRetry,
}: {
  error?: string
  onRetry: () => void
}) {
  const navigate = useNavigate()
  return (
    <SettingsPage
      icon={<LuMoveRight />}
      title="Transfer Spaces"
      onBack={() => navigate({ path: '../../' })}
    >
      {error ? (
        <div role="alert" className="space-y-3">
          <p className="text-foreground text-sm">
            An earlier transfer may be unfinished, and it could not be read.
          </p>
          <p className="text-foreground-alt/60 text-xs break-words">{error}</p>
          <DashboardButton
            variant="primary"
            icon={<LuRotateCw className="size-3.5" />}
            onClick={onRetry}
          >
            Try again
          </DashboardButton>
        </div>
      ) : (
        <p role="status" className="text-foreground-alt/60 text-xs">
          Checking for an unfinished transfer…
        </p>
      )}
    </SettingsPage>
  )
}

// useTransferProgress watches the transfer progress once the transfer has
// started. The stream is not connected before the start RPC has returned.
function useTransferProgress(started: boolean) {
  const sessionResource = SessionContext.useContext()
  const progress = useStreamingResource(
    sessionResource,
    (session, signal) =>
      started ? session.watchTransferProgress(signal) : emptyProgress(),
    [started],
  )
  return progress.value?.state ?? null
}

async function* emptyProgress(): AsyncGenerator<never> {}

// useSpaceSelection tracks which of the inventory spaces are selected for
// transfer. Every space starts selected.
function useSpaceSelection(spaces: SpaceSoListEntry[]) {
  const [deselected, setDeselected] = useState<ReadonlySet<string>>(new Set())

  const selectedSpaces = useMemo(
    () =>
      new Set(
        spaces
          .map((sp) => sp.entry?.ref?.providerResourceRef?.id ?? '')
          .filter((id) => !deselected.has(id)),
      ),
    [spaces, deselected],
  )

  const toggleSpace = (id: string) => {
    const next = new Set(deselected)
    if (!next.delete(id)) next.add(id)
    setDeselected(next)
  }

  return { selectedSpaces, toggleSpace }
}

// useTransferDraft holds the source, target, and mode the user is choosing. The
// current account defaults to the target, which "Bring another account's Spaces
// into this one" promises, and the mode to the one that deletes nothing.
// Choosing an account for one side that the other side holds swaps the two.
function useTransferDraft(recovery: TransferRecovery | null) {
  const currentIdx = useSessionIndex()
  const [sourceIdx, setSourceIdx] = useState<number | null>(
    recovery?.sourceIdx ?? null,
  )
  const [targetIdx, setTargetIdx] = useState<number | null>(
    recovery?.targetIdx ?? currentIdx ?? null,
  )
  const [mode, setMode] = useState<TransferMode>(
    recovery?.mode ?? TransferMode.TransferMode_MIRROR,
  )
  const chooseSource = (idx: number) => {
    if (idx === targetIdx) setTargetIdx(sourceIdx)
    setSourceIdx(idx)
  }
  const chooseTarget = (idx: number) => {
    if (idx === sourceIdx) setSourceIdx(targetIdx)
    setTargetIdx(idx)
  }
  return { sourceIdx, chooseSource, targetIdx, chooseTarget, mode, setMode }
}

// useTransferInventory fetches the spaces of the source session while the
// wizard is at the inventory or progress step.
function useTransferInventory(
  session: Session | null | undefined,
  step: WizardStep,
  sourceIdx: number | null,
) {
  const inventoryIdx =
    step === 'inventory' || step === 'progress' ? sourceIdx : null
  const { data: inventory, loading } = usePromise(
    useCallback(
      (signal?: AbortSignal) => {
        if (!session || inventoryIdx == null) return Promise.resolve(null)
        return session.getTransferInventory(inventoryIdx, signal)
      },
      [session, inventoryIdx],
    ),
  )
  const spaces: SpaceSoListEntry[] = useMemo(
    () => inventory?.spaces ?? [],
    [inventory?.spaces],
  )
  return { spaces, loading }
}

// TransferWizardSteps runs the wizard steps from the initial recovery state.
function TransferWizardSteps({
  recovery,
}: {
  recovery: TransferRecovery | null
}) {
  const sessionResource = SessionContext.useContext()
  const session = useResourceValue(sessionResource)
  const navigate = useNavigate()
  const draft = useTransferDraft(recovery)
  const { sourceIdx, targetIdx, mode } = draft

  const [step, setStep] = useState<WizardStep>(
    recovery?.started ? 'progress' : 'select',
  )
  const [error, setError] = useState<string | null>(recovery?.error ?? null)
  const [transferStarted, setTransferStarted] = useState(
    recovery?.started ?? false,
  )

  const handleBack = () => navigate({ path: '../../' })

  const { spaces, loading: inventoryLoading } = useTransferInventory(
    session,
    step,
    sourceIdx,
  )
  const { selectedSpaces, toggleSpace } = useSpaceSelection(spaces)
  const sourceName = useAccountTitle(sourceIdx)
  const targetName = useAccountTitle(targetIdx)

  // Merge and Migrate delete the source, and its name with it, so keep the name
  // for the last step.
  const [deletedName, setDeletedName] = useState<string | null>(null)
  const setOpenMenu = useBottomBarSetOpenMenu()

  const handleStartTransfer = async () => {
    if (!session || sourceIdx == null || targetIdx == null) return
    setError(null)
    setDeletedName(
      mode === TransferMode.TransferMode_MIRROR ? null : sourceName,
    )
    try {
      await session.startTransfer({
        sourceSessionIndex: sourceIdx,
        targetSessionIndex: targetIdx,
        mode,
        spaceIds:
          mode === TransferMode.TransferMode_MIRROR ? [...selectedSpaces] : [],
      })
      setTransferStarted(true)
      setStep('progress')
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }

  const handleCancel = async () => {
    if (!session) return
    try {
      await session.cancelTransfer()
    } catch {
      // ignore cancel errors
    }
    handleBack()
  }

  // Show the target's Spaces when the transfer completes. The wizard opens from
  // the account panel, which would otherwise cover them.
  const handleComplete = () => {
    setOpenMenu?.('')
    if (targetIdx != null) {
      navigate({ path: `/u/${targetIdx}/` })
    } else {
      handleBack()
    }
  }

  const transferState = useTransferProgress(transferStarted)
  const { shownStep, shownError } = resolveShownStep(step, error, transferState)

  return (
    <SettingsPage
      icon={<LuMoveRight />}
      title="Transfer Spaces"
      description={stepDescription(shownStep, mode, sourceName, targetName)}
      onBack={shownStep === 'select' ? handleBack : () => setStep('select')}
      backDisabled={shownStep === 'progress' || shownStep === 'complete'}
    >
      <div>
        <div className="border-foreground/6 bg-background-card/30 overflow-hidden rounded-lg border">
          <div className="space-y-4 px-3.5 py-4">
            <WizardBody
              step={shownStep}
              draft={draft}
              spaces={spaces}
              inventoryLoading={inventoryLoading}
              selectedSpaces={selectedSpaces}
              onToggleSpace={toggleSpace}
              transferState={transferState}
              targetName={targetName}
              deletedName={deletedName}
              error={shownError}
            />
          </div>

          <div className="border-foreground/6 flex justify-end gap-1.5 border-t px-3.5 py-2.5">
            <WizardAction
              step={shownStep}
              canProceed={
                sourceIdx != null &&
                targetIdx != null &&
                sourceIdx !== targetIdx
              }
              hasSelection={
                mode === TransferMode.TransferMode_MIRROR
                  ? selectedSpaces.size > 0
                  : spaces.length > 0
              }
              mode={mode}
              targetName={targetName}
              onNext={() => setStep('inventory')}
              onStart={() => void handleStartTransfer()}
              onCancel={() => void handleCancel()}
              onComplete={handleComplete}
            />
          </div>
        </div>

        {shownError && shownStep !== 'progress' && (
          <p role="alert" className="text-destructive mt-3 text-xs">
            {shownError}
          </p>
        )}
      </div>
    </SettingsPage>
  )
}

type TransferState = ReturnType<typeof useTransferProgress>

// resolveShownStep advances the progress step to complete when the transfer
// finishes, and reports the failure message when it fails.
function resolveShownStep(
  step: WizardStep,
  error: string | null,
  transferState: TransferState,
): { shownStep: WizardStep; shownError: string | null } {
  if (step !== 'progress') return { shownStep: step, shownError: error }

  switch (transferState?.phase) {
    case TransferPhase.TransferPhase_COMPLETE:
      return { shownStep: 'complete', shownError: error }
    case TransferPhase.TransferPhase_FAILED:
      return {
        shownStep: step,
        shownError: transferState.errorMessage ?? 'Transfer failed',
      }
    default:
      return { shownStep: step, shownError: error }
  }
}

// WizardBody renders the content of a wizard step.
function WizardBody({
  step,
  draft,
  spaces,
  inventoryLoading,
  selectedSpaces,
  onToggleSpace,
  transferState,
  targetName,
  deletedName,
  error,
}: {
  step: WizardStep
  draft: ReturnType<typeof useTransferDraft>
  spaces: SpaceSoListEntry[]
  inventoryLoading: boolean
  selectedSpaces: ReadonlySet<string>
  onToggleSpace: (id: string) => void
  transferState: TransferState
  targetName: string
  deletedName: string | null
  error: string | null
}) {
  const sessions = useSessionList().value?.sessions
  const sessionOptions = useMemo(
    () =>
      (sessions ?? []).map((s) => ({
        index: s.sessionIndex ?? 0,
        providerId: s.sessionRef?.providerResourceRef?.providerId ?? '',
      })),
    [sessions],
  )

  switch (step) {
    case 'select':
      return (
        <SelectStep
          sessionOptions={sessionOptions}
          sourceIdx={draft.sourceIdx}
          targetIdx={draft.targetIdx}
          mode={draft.mode}
          onSourceChange={draft.chooseSource}
          onTargetChange={draft.chooseTarget}
          onModeChange={draft.setMode}
        />
      )
    case 'inventory':
      return (
        <InventoryStep
          spaces={spaces}
          loading={inventoryLoading}
          selectedSpaces={selectedSpaces}
          // Merge and Migrate delete the source, so they move every Space.
          onToggle={
            draft.mode === TransferMode.TransferMode_MIRROR
              ? onToggleSpace
              : null
          }
        />
      )
    case 'progress':
      return (
        <ProgressStep
          transferState={transferState}
          spaces={spaces}
          error={error}
        />
      )
    case 'complete':
      return (
        <CompleteStep
          spaceCount={transferState?.spaces?.length ?? spaces.length}
          copied={draft.mode === TransferMode.TransferMode_MIRROR}
          targetName={targetName}
          deletedName={deletedName}
        />
      )
  }
}

// useAccountTitle returns the name of the account at a session index.
function useAccountTitle(sessionIdx: number | null): string {
  return accountTitle(useSessionMetadata(sessionIdx), sessionIdx ?? 0)
}

// stepDescription returns the subtitle for a wizard step. Before the transfer
// starts it says which account loses what.
function stepDescription(
  step: WizardStep,
  mode: TransferMode,
  sourceName: string,
  targetName: string,
): string {
  switch (step) {
    case 'select':
      return "Bring one account's Spaces into another."
    case 'inventory':
      return mode === TransferMode.TransferMode_MIRROR
        ? `Copy from ${sourceName} into ${targetName}. ${sourceName} keeps its Spaces.`
        : `Move every Space from ${sourceName} into ${targetName}, then delete ${sourceName}.`
    case 'progress':
      return 'Transfer in progress…'
    case 'complete':
      return 'Done.'
  }
}

// WizardAction renders the footer button for a wizard step.
function WizardAction({
  step,
  canProceed,
  hasSelection,
  mode,
  targetName,
  onNext,
  onStart,
  onCancel,
  onComplete,
}: {
  step: WizardStep
  canProceed: boolean
  hasSelection: boolean
  mode: TransferMode
  targetName: string
  onNext: () => void
  onStart: () => void
  onCancel: () => void
  onComplete: () => void
}) {
  switch (step) {
    case 'select':
      return (
        <DashboardButton
          variant="primary"
          icon={null}
          onClick={onNext}
          disabled={!canProceed}
        >
          Next
          <LuArrowRight className="size-3.5" />
        </DashboardButton>
      )
    case 'inventory':
      return (
        <DashboardButton
          variant="primary"
          icon={<LuMerge className="size-3.5" />}
          onClick={onStart}
          disabled={!hasSelection}
        >
          {mode === TransferMode.TransferMode_MIRROR
            ? 'Copy Spaces'
            : 'Move Spaces and delete account'}
        </DashboardButton>
      )
    case 'progress':
      return (
        <DashboardButton
          variant="destructive"
          icon={<LuX className="size-3.5" />}
          onClick={onCancel}
        >
          Cancel
        </DashboardButton>
      )
    case 'complete':
      return (
        <DashboardButton
          variant="primary"
          icon={<LuCheck className="size-3.5" />}
          onClick={onComplete}
        >
          Open {targetName}
        </DashboardButton>
      )
  }
}

// AccountOption renders one account by the name the account list shows.
function AccountOption({
  index,
  selected,
  onSelect,
}: {
  index: number
  selected: boolean
  onSelect: () => void
}) {
  const metadata = useSessionMetadata(index)
  return (
    <RadioOption
      selected={selected}
      onSelect={onSelect}
      label={accountTitle(metadata, index)}
      description={accountDescription(metadata)}
    />
  )
}

// SelectStep renders the source/target session picker and mode selector.
function SelectStep({
  sessionOptions,
  sourceIdx,
  targetIdx,
  mode,
  onSourceChange,
  onTargetChange,
  onModeChange,
}: {
  sessionOptions: { index: number; providerId: string }[]
  sourceIdx: number | null
  targetIdx: number | null
  mode: TransferMode
  onSourceChange: (idx: number) => void
  onTargetChange: (idx: number) => void
  onModeChange: (mode: TransferMode) => void
}) {
  return (
    <>
      <div>
        <span className="text-foreground mb-2 block text-xs font-medium">
          From
        </span>
        <div className="space-y-1.5">
          {sessionOptions.map((s) => (
            <AccountOption
              key={`src-${s.index}`}
              index={s.index}
              selected={sourceIdx === s.index}
              onSelect={() => onSourceChange(s.index)}
            />
          ))}
        </div>
      </div>

      <div>
        <span className="text-foreground mb-2 block text-xs font-medium">
          Into
        </span>
        <div className="space-y-1.5">
          {sessionOptions.map((s) => (
            <AccountOption
              key={`tgt-${s.index}`}
              index={s.index}
              selected={targetIdx === s.index}
              onSelect={() => onTargetChange(s.index)}
            />
          ))}
        </div>
      </div>

      <div>
        <span className="text-foreground mb-2 block text-xs font-medium">
          How
        </span>
        <div className="space-y-1.5">
          <RadioOption
            selected={mode === TransferMode.TransferMode_MIRROR}
            onSelect={() => onModeChange(TransferMode.TransferMode_MIRROR)}
            icon={<LuCopy className="size-4" />}
            label="Copy"
            description="Copy Spaces and keep both accounts."
          />
          <RadioOption
            selected={mode === TransferMode.TransferMode_MERGE}
            onSelect={() => onModeChange(TransferMode.TransferMode_MERGE)}
            icon={<LuMerge className="size-4" />}
            label="Merge"
            description="Move every Space, then delete the account they came from."
          />
          <RadioOption
            selected={mode === TransferMode.TransferMode_MIGRATE}
            onSelect={() => onModeChange(TransferMode.TransferMode_MIGRATE)}
            icon={<LuMoveRight className="size-4" />}
            label="Migrate"
            description="Merge between this device and Cloud, and keep the account's key."
          />
        </div>
      </div>
    </>
  )
}

// InventoryStep lists the spaces that will be transferred. With onToggle each
// has a checkbox; without it every space goes.
function InventoryStep({
  spaces,
  loading,
  selectedSpaces,
  onToggle,
}: {
  spaces: SpaceSoListEntry[]
  loading: boolean
  selectedSpaces: ReadonlySet<string>
  onToggle: ((id: string) => void) | null
}) {
  if (loading) {
    return (
      <div className="flex items-center justify-center py-8">
        <Spinner size="md" variant="muted" />
      </div>
    )
  }

  if (spaces.length === 0) {
    return (
      <p className="text-foreground-alt py-4 text-center text-xs">
        This account has no Spaces to transfer.
      </p>
    )
  }

  if (!onToggle) {
    return (
      <ul className="space-y-1.5" aria-label="Spaces that will move">
        {spaces.map((sp) => (
          <li
            key={sp.entry?.ref?.providerResourceRef?.id ?? ''}
            className="border-foreground/8 text-foreground rounded-md border px-3 py-2 text-xs"
          >
            {spaceName(sp)}
          </li>
        ))}
      </ul>
    )
  }

  const selectedCount = selectedSpaces.size

  return (
    <div>
      <p className="text-foreground-alt mb-3 text-xs">
        {selectedCount} of {spaces.length} selected
      </p>
      <div className="space-y-1.5">
        {spaces.map((sp) => {
          const id = sp.entry?.ref?.providerResourceRef?.id ?? ''
          const checked = selectedSpaces.has(id)
          return (
            <button
              key={id}
              type="button"
              onClick={() => onToggle(id)}
              className={cn(
                'border-foreground/8 flex w-full items-center gap-2.5 rounded-md border px-3 py-2 text-left transition-colors',
                checked ? 'bg-brand/5' : 'bg-background/20 opacity-60',
              )}
            >
              <div className="flex size-5 shrink-0 items-center justify-center">
                {checked ? (
                  <LuSquareCheck className="text-brand size-4" />
                ) : (
                  <LuSquare className="text-foreground-alt size-4" />
                )}
              </div>
              <p className="text-foreground text-xs">{spaceName(sp)}</p>
            </button>
          )
        })}
      </div>
    </div>
  )
}

// spaceName returns a Space's name, or its ID when it has none.
function spaceName(space: SpaceSoListEntry): string {
  return (
    space.spaceMeta?.name ||
    space.entry?.ref?.providerResourceRef?.id ||
    'Unnamed'
  )
}

// phaseLabel returns a human-readable label for a transfer phase.
function phaseLabel(phase: TransferPhase): string {
  switch (phase) {
    case TransferPhase.TransferPhase_IDLE:
      return 'Waiting'
    case TransferPhase.TransferPhase_SCANNING:
      return 'Scanning'
    case TransferPhase.TransferPhase_COPYING_BLOCKS:
      return 'Copying blocks'
    case TransferPhase.TransferPhase_COPYING_SO:
      return 'Copying data'
    case TransferPhase.TransferPhase_CLEANUP:
      return 'Cleaning up'
    case TransferPhase.TransferPhase_COMPLETE:
      return 'Complete'
    case TransferPhase.TransferPhase_NOT_MOVED:
      return 'Not moved'
    case TransferPhase.TransferPhase_FAILED:
      return 'Failed'
    default:
      return 'Unknown'
  }
}

// ProgressStep shows the transfer progress with per-space details.
function ProgressStep({
  transferState,
  spaces,
  error,
}: {
  // spaces names the transferred Spaces.
  spaces: SpaceSoListEntry[]
  transferState:
    | {
        phase?: TransferPhase
        spaces?: {
          sharedObjectId?: string
          phase?: TransferPhase
          notMovedReason?: string
          blocksCopied?: bigint
          meta?: { bodyType?: string; bodyMeta?: Uint8Array }
        }[]
        errorMessage?: string
      }
    | null
    | undefined
  error: string | null
}) {
  const phase = transferState?.phase ?? TransferPhase.TransferPhase_IDLE
  const spaceStates = transferState?.spaces ?? []
  const names = new Map(
    spaces.map((sp) => [
      sp.entry?.ref?.providerResourceRef?.id ?? '',
      spaceName(sp),
    ]),
  )
  // The transfer moves Spaces in order, so the current one is the first
  // that has neither moved nor been left where it is.
  const current = spaceStates.findIndex(
    (sp) =>
      sp.phase !== TransferPhase.TransferPhase_COMPLETE &&
      sp.phase !== TransferPhase.TransferPhase_NOT_MOVED,
  )
  const notMoved = spaceStates.filter(
    (sp) => sp.phase === TransferPhase.TransferPhase_NOT_MOVED,
  ).length
  const ended =
    phase === TransferPhase.TransferPhase_COMPLETE ||
    phase === TransferPhase.TransferPhase_NOT_MOVED ||
    phase === TransferPhase.TransferPhase_FAILED
  const copying =
    phase === TransferPhase.TransferPhase_COPYING_BLOCKS && current >= 0

  return (
    <div>
      <div className="mb-4 flex items-center gap-2">
        {!ended && <Spinner variant="brand" />}
        {phase === TransferPhase.TransferPhase_COMPLETE && (
          <LuCheck className="text-brand size-4" />
        )}
        {(phase === TransferPhase.TransferPhase_FAILED ||
          phase === TransferPhase.TransferPhase_NOT_MOVED) && (
          <LuX className="text-destructive size-4" />
        )}
        <p className="text-foreground text-xs font-medium">
          {phase === TransferPhase.TransferPhase_NOT_MOVED
            ? `Finished, ${notMoved} not moved`
            : phaseLabel(phase)}
        </p>
        {copying && (
          <p className="text-foreground-alt text-xs">
            Space {current + 1} of {spaceStates.length},{' '}
            {Number(spaceStates[current].blocksCopied ?? 0n)} blocks copied
          </p>
        )}
      </div>

      {spaceStates.length > 0 && (
        <div className="space-y-2">
          {spaceStates.map((sp) => {
            const spPhase = sp.phase ?? TransferPhase.TransferPhase_IDLE

            return (
              <div
                key={sp.sharedObjectId}
                className="border-foreground/10 rounded-md border p-2.5"
              >
                <div className="flex items-center justify-between">
                  <p className="text-foreground text-xs">
                    {names.get(sp.sharedObjectId ?? '') ?? sp.sharedObjectId}
                  </p>
                  <p className="text-foreground-alt text-xs">
                    {phaseLabel(spPhase)}
                  </p>
                </div>
                {sp.notMovedReason && (
                  <p className="text-foreground-alt mt-1 text-xs">
                    {sp.notMovedReason}
                  </p>
                )}
              </div>
            )
          })}
        </div>
      )}

      {error && <p className="text-destructive mt-3 text-xs">{error}</p>}
    </div>
  )
}

// CompleteStep shows the transfer completion message.
function CompleteStep({
  spaceCount,
  copied,
  targetName,
  deletedName,
}: {
  spaceCount: number
  // copied is true when the source kept its Spaces.
  copied: boolean
  targetName: string
  // deletedName is the source account the transfer deleted, if any.
  deletedName: string | null
}) {
  return (
    <div className="flex flex-col items-center py-6">
      <div className="bg-brand/10 mb-3 flex size-7 items-center justify-center rounded-md">
        <LuCheck className="text-brand size-4" />
      </div>
      <p className="text-foreground text-xs font-medium">Transfer complete</p>
      <p className="text-foreground-alt mt-1 text-xs">
        {spaceCount} {spaceCount !== 1 ? 'Spaces' : 'Space'}{' '}
        {copied ? 'copied' : 'moved'} into {targetName}.
        {deletedName && ` ${deletedName} is deleted.`}
      </p>
    </div>
  )
}
