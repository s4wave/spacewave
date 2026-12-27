import { useCallback, useMemo, useReducer } from 'react'
import { LuKeyRound } from 'react-icons/lu'

import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import {
  SpaceControl,
  type QuorumHealthState,
  type SpaceSharingState,
} from '@s4wave/sdk/space/space.pb.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { SpaceContext } from '@s4wave/web/contexts/resource-contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { Button } from '@s4wave/web/ui/button.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@s4wave/web/ui/dialog.js'
import {
  SettingsCard,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'
import { toast } from '@s4wave/web/ui/toast.js'

import { deviceName } from './device-name.js'
import { RecoverySharesButton } from './RecoverySharesButton.js'
import { useShowTechnicalDetails } from './useShowTechnicalDetails.js'

type WizardPhase =
  | 'closed'
  | 'entering'
  | 'submitting'
  | 'needs_more_shares'
  | 'recovered'
  | 'error'

interface ShareSlot {
  id: string
  label: string
  value: string
}

interface WizardState {
  phase: WizardPhase
  shares: ShareSlot[]
  removePeerIds: string[]
  sharesAvailable: number
  sharesNeeded: number
  errorMessage: string
}

type WizardAction =
  | { type: 'open'; sharesNeeded: number; unreachablePeerIds: string[] }
  | { type: 'close' }
  | { type: 'set_share'; id: string; value: string }
  | { type: 'toggle_peer'; peerId: string }
  | { type: 'submit_start' }
  | { type: 'needs_more'; sharesAvailable: number; sharesNeeded: number }
  | { type: 'submit_success' }
  | { type: 'submit_error'; message: string }

const initialWizardState: WizardState = {
  phase: 'closed',
  shares: [],
  removePeerIds: [],
  sharesAvailable: 0,
  sharesNeeded: 2,
  errorMessage: '',
}

// wizardReducer keeps the recovery wizard as a single state machine and clears
// in-memory share strings whenever the dialog closes or recovery succeeds.
function wizardReducer(state: WizardState, action: WizardAction): WizardState {
  switch (action.type) {
    case 'open': {
      const count = Math.max(1, action.sharesNeeded)
      return {
        phase: 'entering',
        shares: Array.from({ length: count }, (_, i) => ({
          id: `quorum-recovery-share-${i + 1}`,
          label: `Recovery share ${i + 1}`,
          value: '',
        })),
        removePeerIds: [...action.unreachablePeerIds],
        sharesAvailable: 0,
        sharesNeeded: count,
        errorMessage: '',
      }
    }
    case 'close':
      return initialWizardState
    case 'set_share':
      return {
        ...state,
        shares: state.shares.map((slot) =>
          slot.id === action.id ? { ...slot, value: action.value } : slot,
        ),
        errorMessage: '',
      }
    case 'toggle_peer': {
      const exists = state.removePeerIds.includes(action.peerId)
      const next = exists
        ? state.removePeerIds.filter((id) => id !== action.peerId)
        : [...state.removePeerIds, action.peerId]
      return { ...state, removePeerIds: next }
    }
    case 'submit_start':
      return { ...state, phase: 'submitting', errorMessage: '' }
    case 'needs_more':
      return {
        ...state,
        phase: 'needs_more_shares',
        sharesAvailable: action.sharesAvailable,
        sharesNeeded: action.sharesNeeded,
      }
    case 'submit_success':
      // Scrub all entered shares from component state immediately on success.
      return {
        ...initialWizardState,
        phase: 'recovered',
      }
    case 'submit_error':
      return {
        ...state,
        phase: 'error',
        errorMessage: action.message,
      }
  }
}

// RecoverySummary is the title and sentence of the Recovery card.
interface RecoverySummary {
  title: string
  text: string
}

// EMPTY_SHARES is the reason a recovery with no shares entered stops.
const EMPTY_SHARES = 'Enter at least one recovery share.'

// recoveryFailureText names the failed press before the error's own words,
// and leaves the wizard's own reasons as they are.
function recoveryFailureText(message: string): string {
  if (message === EMPTY_SHARES) return message
  return `Couldn't recover the Space. ${message}`
}

// recoverySummary says in the owner's words whether the Space can approve
// changes and whether recovery shares can help. Older builds made an envelope
// for every new Space and showed its shares to nobody, so only
// recoverySharesHandedOut means that somebody can recover.
function recoverySummary(health: QuorumHealthState): RecoverySummary {
  const handedOut = !!health.recoverySharesHandedOut
  if (health.degraded) {
    return {
      title: "Changes can't be approved right now",
      text: handedOut
        ? 'You can keep editing. Enter your recovery shares to take back control and remove devices that are gone.'
        : 'You can keep editing. Nobody holds recovery shares, so changes wait until enough members are back.',
    }
  }
  if (handedOut) {
    return {
      title: 'Recovery is set up',
      text: `With any ${health.sharesNeeded || 2} of the ${health.totalShares || 3} recovery shares, you can take back control when members can't approve changes. They don't replace a lost device, so export a copy too.`,
    }
  }
  return {
    title: 'Recovery is not set up',
    text: "With recovery shares, you can take back control when members can't approve changes. They don't replace a lost device, so export a copy too.",
  }
}

// SpaceRecoverySection shows Shamir quorum recovery status in Space Settings,
// hands out recovery shares, and launches the guided recovery wizard, without
// persisting secrets in browser storage.
export function SpaceRecoverySection() {
  const { quorumHealthState, spaceSharingState } =
    SpaceContainerContext.useContext()
  const space = useResourceValue(SpaceContext.useContext())
  const [wizard, dispatch] = useReducer(wizardReducer, initialWizardState)

  const openWizard = useCallback(() => {
    dispatch({
      type: 'open',
      sharesNeeded: quorumHealthState?.sharesNeeded || 2,
      unreachablePeerIds: quorumHealthState?.unreachableVoterPeerIds ?? [],
    })
  }, [quorumHealthState])

  const submitRecovery = useCallback(async () => {
    if (!space) return
    const nonEmptyShares = wizard.shares
      .map((s) => s.value.trim())
      .filter((s) => s.length > 0)
    if (nonEmptyShares.length === 0) {
      dispatch({
        type: 'submit_error',
        message: EMPTY_SHARES,
      })
      return
    }
    dispatch({ type: 'submit_start' })
    try {
      const resp = await space.executeQuorumRecovery({
        shares: nonEmptyShares,
        removePeerIds: wizard.removePeerIds,
        targetControl: SpaceControl.SpaceControl_OWNER,
      })
      if (!resp.recovered) {
        dispatch({
          type: 'needs_more',
          sharesAvailable: resp.sharesAvailable ?? 0,
          sharesNeeded: resp.sharesNeeded ?? wizard.sharesNeeded,
        })
        return
      }
      dispatch({ type: 'submit_success' })
      toast.info('Space recovered', {
        description:
          'You control the Space again. You can add and remove devices.',
      })
    } catch (err) {
      dispatch({
        type: 'submit_error',
        message: err instanceof Error ? err.message : String(err),
      })
    }
  }, [space, wizard.removePeerIds, wizard.shares, wizard.sharesNeeded])

  if (!quorumHealthState) {
    return null
  }

  const degraded = !!quorumHealthState.degraded
  const handedOut = !!quorumHealthState.recoverySharesHandedOut
  const unreachable = quorumHealthState.unreachableVoterPeerIds ?? []
  const dialogOpen = wizard.phase !== 'closed' && wizard.phase !== 'recovered'

  const summary = recoverySummary(quorumHealthState)

  return (
    <SettingsSection title="Recovery">
      <SettingsCard>
        <div
          id="space-settings-recovery"
          data-testid="space-recovery-summary"
          className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-3"
        >
          <div className="min-w-0 flex-1 basis-48">
            <h3 className="text-foreground text-xs font-medium break-words select-none">
              {summary.title}
            </h3>
            <p className="text-foreground-alt/60 mt-0.5 text-xs leading-relaxed">
              {summary.text}
            </p>
          </div>
          {!degraded && spaceSharingState?.canSetControl && (
            <RecoverySharesButton replacing={handedOut} />
          )}
          {degraded && handedOut && (
            <DashboardButton
              variant="primary"
              icon={<LuKeyRound aria-hidden className="size-3.5" />}
              onClick={openWizard}
              className="ml-auto shrink-0"
            >
              Recover Space
            </DashboardButton>
          )}
        </div>
      </SettingsCard>

      <QuorumRecoveryDialog
        open={dialogOpen}
        wizard={wizard}
        unreachable={unreachable}
        sharingState={spaceSharingState}
        dispatch={dispatch}
        onSubmit={() => void submitRecovery()}
      />
    </SettingsSection>
  )
}

// QuorumRecoveryDialogProps are the props of a QuorumRecoveryDialog.
interface QuorumRecoveryDialogProps {
  open: boolean
  wizard: WizardState
  unreachable: string[]
  sharingState?: SpaceSharingState | null
  dispatch: React.Dispatch<WizardAction>
  onSubmit: () => void
}

// QuorumRecoveryDialog collects threshold Shamir shares in ephemeral component
// state and submits them directly to Go without browser storage persistence.
// Unreachable devices read by their member's name; their peer IDs show only
// while the technical details choice is on.
function QuorumRecoveryDialog({
  open,
  wizard,
  unreachable,
  sharingState,
  dispatch,
  onSubmit,
}: QuorumRecoveryDialogProps) {
  const removePeerSet = useMemo(
    () => new Set(wizard.removePeerIds),
    [wizard.removePeerIds],
  )
  const [showDetails] = useShowTechnicalDetails()
  const submitting = wizard.phase === 'submitting'

  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => !nextOpen && dispatch({ type: 'close' })}
    >
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Recover this Space</DialogTitle>
          <DialogDescription>
            Enter {wizard.sharesNeeded} of your recovery shares to take back
            control, so you can add and remove devices again. What you type here
            is never saved in the browser.
          </DialogDescription>
        </DialogHeader>

        <div className="min-w-0 space-y-3 py-1">
          {unreachable.length > 0 && (
            <fieldset className="min-w-0 space-y-1">
              <legend className="text-foreground-alt mb-1 text-xs font-medium">
                Remove devices that can't be reached
              </legend>
              {unreachable.map((peerId) => (
                <label
                  key={peerId}
                  className="text-foreground flex min-w-0 items-start gap-2 text-xs"
                >
                  <input
                    type="checkbox"
                    className="mt-0.5 shrink-0"
                    checked={removePeerSet.has(peerId)}
                    disabled={submitting}
                    onChange={() => dispatch({ type: 'toggle_peer', peerId })}
                  />
                  <span className="min-w-0">
                    <span className="block break-words">
                      {sharingState
                        ? deviceName(sharingState, peerId, 'Unknown device')
                        : 'Unknown device'}
                    </span>
                    {showDetails && (
                      <span className="text-foreground-alt/60 block font-mono break-all">
                        {peerId}
                      </span>
                    )}
                  </span>
                </label>
              ))}
            </fieldset>
          )}

          <div className="space-y-2">
            {wizard.shares.map((slot) => (
              <div key={slot.id} className="space-y-1">
                <label
                  htmlFor={slot.id}
                  className="text-foreground-alt block text-xs"
                >
                  {slot.label}
                </label>
                <input
                  id={slot.id}
                  type="password"
                  autoComplete="off"
                  spellCheck={false}
                  value={slot.value}
                  disabled={submitting}
                  placeholder="SWREC1-..."
                  onChange={(e) =>
                    dispatch({
                      type: 'set_share',
                      id: slot.id,
                      value: e.target.value,
                    })
                  }
                  className="border-foreground/15 bg-background text-foreground w-full min-w-0 rounded-md border px-2.5 py-1.5 font-mono text-xs"
                />
              </div>
            ))}
          </div>

          {wizard.phase === 'needs_more_shares' && (
            <ViewerNotice
              testId="space-recovery-needs-more"
              role="alert"
              tone="warning"
            >
              {wizard.sharesAvailable} of {wizard.sharesNeeded} shares accepted.
              Enter another share to finish.
            </ViewerNotice>
          )}

          {wizard.phase === 'error' && wizard.errorMessage && (
            <ViewerNotice
              testId="space-recovery-error"
              role="alert"
              tone="alert"
            >
              {recoveryFailureText(wizard.errorMessage)}
            </ViewerNotice>
          )}
        </div>

        <DialogFooter>
          <Button
            size="sm"
            variant="ghost"
            onClick={() => dispatch({ type: 'close' })}
            disabled={submitting}
          >
            Cancel
          </Button>
          <Button size="sm" onClick={onSubmit} disabled={submitting}>
            {submitting ? 'Recovering…' : 'Recover Space'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
