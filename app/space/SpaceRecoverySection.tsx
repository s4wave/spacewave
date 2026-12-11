import { useCallback, useMemo, useReducer } from 'react'
import { LuKeyRound, LuTriangleAlert } from 'react-icons/lu'

import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { SpaceControl } from '@s4wave/sdk/space/space.pb.js'
import { SpaceContext } from '@s4wave/web/contexts/contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/SpaceContainerContext.js'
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
import { toast } from '@s4wave/web/ui/toaster.js'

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
          label: `Recovery Share ${i + 1}`,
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

// recoverySummaryText returns the plain status sentence for the Recovery card.
function recoverySummaryText(
  degraded: boolean,
  hasEnvelope: boolean,
  sharesNeeded: number,
  totalShares: number,
): string {
  if (degraded) {
    return 'Local edits continue normally. Enter your recovery shares to restore membership changes and checkpoints.'
  }
  if (hasEnvelope) {
    return `Recovery is set up. ${sharesNeeded} of ${totalShares} recovery shares are needed if a device is permanently lost.`
  }
  return 'Recovery is not set up for this Space.'
}

// SpaceRecoverySection shows Shamir quorum recovery status in Space Settings
// and launches the guided recovery wizard without persisting secrets in browser
// storage.
export function SpaceRecoverySection() {
  const { quorumHealthState } = SpaceContainerContext.useContext()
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
        message: 'Enter at least one Shamir recovery share.',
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
      toast.info('Space quorum recovered', {
        description:
          'Control has been restored. Device removal and checkpoints can resume.',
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
  const hasEnvelope = !!quorumHealthState.hasRecoveryEnvelope
  const sharesNeeded = quorumHealthState.sharesNeeded || 2
  const totalShares = quorumHealthState.totalShares || 3
  const unreachable = quorumHealthState.unreachableVoterPeerIds ?? []
  const dialogOpen = wizard.phase !== 'closed' && wizard.phase !== 'recovered'

  return (
    <SettingsSection title="Recovery">
      <SettingsCard>
        <div
          id="space-settings-recovery"
          className="flex items-center justify-between gap-3 px-3.5 py-3"
        >
          <div className="min-w-0">
            <h3 className="text-foreground flex items-center gap-1.5 text-xs font-medium select-none">
              {degraded && (
                <LuTriangleAlert
                  aria-hidden
                  className="text-warning size-3.5 shrink-0"
                />
              )}
              {degraded ? 'Quorum degraded' : 'Quorum healthy'}
            </h3>
            <p className="text-foreground-alt/60 mt-0.5 text-xs leading-relaxed">
              {recoverySummaryText(
                degraded,
                hasEnvelope,
                sharesNeeded,
                totalShares,
              )}
            </p>
          </div>
          {hasEnvelope && (
            <DashboardButton
              variant={degraded ? 'primary' : 'default'}
              icon={<LuKeyRound aria-hidden className="size-3.5" />}
              onClick={openWizard}
              className="shrink-0"
            >
              {degraded ? 'Recover quorum' : 'Start recovery'}
            </DashboardButton>
          )}
        </div>
      </SettingsCard>

      <QuorumRecoveryDialog
        open={dialogOpen}
        wizard={wizard}
        unreachable={unreachable}
        dispatch={dispatch}
        onSubmit={() => void submitRecovery()}
      />
    </SettingsSection>
  )
}

interface QuorumRecoveryDialogProps {
  open: boolean
  wizard: WizardState
  unreachable: string[]
  dispatch: React.Dispatch<WizardAction>
  onSubmit: () => void
}

// QuorumRecoveryDialog collects threshold Shamir shares in ephemeral component
// state and submits them directly to Go without browser storage persistence.
function QuorumRecoveryDialog({
  open,
  wizard,
  unreachable,
  dispatch,
  onSubmit,
}: QuorumRecoveryDialogProps) {
  const removePeerSet = useMemo(
    () => new Set(wizard.removePeerIds),
    [wizard.removePeerIds],
  )
  const submitting = wizard.phase === 'submitting'

  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => !nextOpen && dispatch({ type: 'close' })}
    >
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Recover Space Quorum</DialogTitle>
          <DialogDescription>
            Enter {wizard.sharesNeeded} Shamir recovery shares to unlock this
            Space&apos;s recovery envelope in Go and restore roster and
            checkpoint authority. Shares are never stored in browser state.
          </DialogDescription>
        </DialogHeader>

        <div className="space-y-3 py-1">
          {unreachable.length > 0 && (
            <div className="space-y-1">
              <div className="text-foreground-alt text-xs font-medium">
                Remove unreachable devices
              </div>
              {unreachable.map((peerId) => (
                <label
                  key={peerId}
                  className="text-foreground flex items-center gap-2 text-xs"
                >
                  <input
                    type="checkbox"
                    checked={removePeerSet.has(peerId)}
                    disabled={submitting}
                    onChange={() => dispatch({ type: 'toggle_peer', peerId })}
                  />
                  <span className="font-mono">{peerId}</span>
                </label>
              ))}
            </div>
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
                  className="border-foreground/15 bg-background text-foreground w-full rounded-md border px-2.5 py-1.5 font-mono text-xs"
                />
              </div>
            ))}
          </div>

          {wizard.phase === 'needs_more_shares' && (
            <p role="alert" className="text-warning text-xs">
              Accepted {wizard.sharesAvailable} of {wizard.sharesNeeded}{' '}
              required shares. Enter another valid share to complete recovery.
            </p>
          )}

          {wizard.phase === 'error' && wizard.errorMessage && (
            <p role="alert" className="text-destructive text-xs">
              {wizard.errorMessage}
            </p>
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
            {submitting ? 'Recovering…' : 'Recover quorum'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
