import { useCallback, useState } from 'react'
import { LuCircleAlert, LuMonitor } from 'react-icons/lu'

import { useWatchStateRpc } from '@aptre/bldr-react'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { configChangeView } from '@s4wave/app/sobject/config-change.js'
import { ConfigChangeStatus } from '@s4wave/app/sobject/ConfigChangeStatus.js'
import type { SharedObjectHealth } from '@s4wave/core/sobject/sobject.pb.js'
import type { Space } from '@s4wave/sdk/space/space.js'
import {
  SpaceControl,
  SpaceSequencer,
  type SpaceSharingState,
} from '@s4wave/sdk/space/space.pb.js'
import {
  WatchSharedObjectHealthRequest,
  WatchSharedObjectHealthResponse,
} from '@s4wave/sdk/session/session.pb.js'
import {
  SessionContext,
  SpaceContext,
} from '@s4wave/web/contexts/resource-contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { Button } from '@s4wave/web/ui/button.js'
import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'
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
  SettingsChoice,
  SettingsChoices,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'
import { toast } from '@s4wave/web/ui/toast.js'

import { deviceName } from './device-name.js'
import { SyncPeerList } from './SyncPeerList.js'
import { useShowTechnicalDetails } from './useShowTechnicalDetails.js'

// TakeOver is the wording of one way to make this device the main device.
interface TakeOver {
  title: string
  description: string
  confirm: string
}

// MAKE_MAIN asks to move the order to this device while the main device works.
const MAKE_MAIN: TakeOver = {
  title: 'Make this the main device?',
  description:
    'This device will put edits in order from now on. Keep it online so edits become final.',
  confirm: 'Make main device',
}

// MAIN_LOST replaces a main device that is gone for good.
const MAIN_LOST: TakeOver = {
  title: 'Replace the lost main device?',
  description:
    'This device carries on from the edits it already has in order. Edits the lost device put in order after that are put in order again here. If the lost device comes back, it no longer decides the order.',
  confirm: 'Replace main device',
}

// PendingSequencer is a sequencer change the watched sharing state does not
// show yet.
interface PendingSequencer {
  from: SpaceSequencer
  to: SpaceSequencer
}

// SpaceSyncSection shows how the Space's edits sync, and lets owners, or the
// group's voters under group control, choose: Merge, where every device keeps
// working and edits combine, or One order, where Spacewave Cloud or a main
// device puts every edit in order. It lists the other devices this device
// syncs the Space with, and shows this device's sharing change while one
// waits to be confirmed. The sequencer terms and peer IDs show in place while
// the technical details choice is on.
export function SpaceSyncSection() {
  const { spaceId, spaceSharingState } = SpaceContainerContext.useContext()
  const space = useResourceValue(SpaceContext.useContext())
  const session = useResourceValue(SessionContext.useContext())
  const health = useSharedObjectHealth(spaceId)
  const retryConfigChange = useCallback(
    async () => session?.spacewave.retrySharedObjectConfigChange(spaceId),
    [session, spaceId],
  )
  const [takeOver, setTakeOver] = useState<TakeOver | null>(null)
  const [showDetails] = useShowTechnicalDetails()

  const current =
    spaceSharingState?.sequencer ?? SpaceSequencer.SpaceSequencer_UNKNOWN
  const closeTakeOver = useCallback(() => setTakeOver(null), [])
  const { sequencer, switching, choose } = useSequencerChoice(
    space,
    current,
    closeTakeOver,
  )

  if (!spaceSharingState || current === SpaceSequencer.SpaceSequencer_UNKNOWN)
    return null

  const choices = spaceSharingState.sequencerChoices ?? []
  // Under group control a voter asks the group to change how edits sync.
  const canManage =
    (spaceSharingState.control === SpaceControl.SpaceControl_GROUP
      ? !!spaceSharingState.canVote
      : !!spaceSharingState.canManage) && !switching
  const merged = sequencer === SpaceSequencer.SpaceSequencer_MERGE
  const canTakeOver =
    canManage &&
    sequencer === SpaceSequencer.SpaceSequencer_OTHER_DEVICE &&
    choices.includes(SpaceSequencer.SpaceSequencer_THIS_DEVICE)

  return (
    <SettingsSection title="How edits sync">
      <SettingsCard>
        <SyncChoice
          sequencer={sequencer}
          choices={choices}
          disabled={!canManage}
          onChoose={(next) => void choose(next)}
        />
        <SyncStatusRow
          state={spaceSharingState}
          sequencer={sequencer}
          switching={switching}
          merged={merged}
          health={health}
          canTakeOver={canTakeOver}
          showDetails={showDetails}
          onRetryConfigChange={retryConfigChange}
          onTakeOver={setTakeOver}
        />
        <SyncPeerList
          state={spaceSharingState}
          peers={health ? (health.syncPeers ?? []) : undefined}
          showDetails={showDetails}
        />
      </SettingsCard>
      <TakeOverDialog
        takeOver={takeOver}
        pending={switching}
        onCancel={() => setTakeOver(null)}
        onConfirm={() => void choose(SpaceSequencer.SpaceSequencer_THIS_DEVICE)}
      />
    </SettingsSection>
  )
}

// SyncStatusRow renders the sync status card row only when at least one line or
// action applies, avoiding an empty DOM child inside SettingsCard's divide-y.
function SyncStatusRow({
  state,
  sequencer,
  switching,
  merged,
  health,
  canTakeOver,
  showDetails,
  onRetryConfigChange,
  onTakeOver,
}: {
  state: SpaceSharingState
  sequencer: SpaceSequencer
  switching: boolean
  merged: boolean
  health: SharedObjectHealth | undefined
  canTakeOver: boolean
  showDetails: boolean
  onRetryConfigChange: () => Promise<unknown>
  onTakeOver: (next: TakeOver) => void
}) {
  const unordered = health?.unorderedCount ?? 0
  const hasContent =
    switching ||
    Boolean(sequencerStatus(state, sequencer)) ||
    (!merged && unordered > 0) ||
    Boolean(configChangeView(health?.configChange)) ||
    canTakeOver ||
    showDetails
  if (!hasContent) return null

  return (
    <div className="space-y-2 px-3.5 py-3">
      <SyncStatus
        state={state}
        sequencer={sequencer}
        switching={switching}
        unordered={unordered}
      />
      <ConfigChangeStatus
        change={health?.configChange}
        showDetails={showDetails}
        onRetry={onRetryConfigChange}
      />
      {canTakeOver && (
        <div className="flex min-w-0 flex-wrap gap-2">
          <DashboardButton
            icon={<LuMonitor aria-hidden className="size-3.5" />}
            onClick={() => onTakeOver(MAKE_MAIN)}
          >
            Make this the main device
          </DashboardButton>
          <DashboardButton
            icon={<LuCircleAlert aria-hidden className="size-3.5" />}
            onClick={() => onTakeOver(MAIN_LOST)}
          >
            The main device is lost
          </DashboardButton>
        </div>
      )}
      {showDetails && (
        <TechnicalDetails merged={merged} peerId={state.sequencerPeerId} />
      )}
    </div>
  )
}

// useSequencerChoice sends a sequencer change and returns the sequencer to
// show. A choice shows as selected from the moment it is made, and stays
// switching until the watched sharing state moves off the sequencer it
// replaced. A failed change, no change, or one the group must approve first
// ends switching early.
function useSequencerChoice(
  space: Space | undefined | null,
  current: SpaceSequencer,
  onSent: () => void,
) {
  const [pending, setPending] = useState<PendingSequencer | null>(null)
  const settled = !pending || pending.from !== current
  if (pending && settled) setPending(null)

  const choose = useCallback(
    async (next: SpaceSequencer) => {
      if (!space) return
      const choice = { from: current, to: next }
      const end = () => setPending((cur) => (cur === choice ? null : cur))
      setPending(choice)
      try {
        const resp = await space.setSpaceSequencer(next)
        onSent()
        if (!resp.changed || resp.awaitingGroup) end()
        if (resp.awaitingGroup) {
          toast.info('Asked the group', {
            description: 'Edits sync the new way once enough members agree.',
          })
        }
      } catch (err) {
        end()
        toast.error("Couldn't change how edits sync", {
          description: err instanceof Error ? err.message : String(err),
        })
      }
    },
    [space, current, onSent],
  )

  return {
    sequencer: settled ? current : pending.to,
    switching: !settled,
    choose,
  }
}

// useSharedObjectHealth watches the shared object's health, or returns
// undefined until the first value arrives.
function useSharedObjectHealth(
  sharedObjectId: string,
): SharedObjectHealth | undefined {
  const session = useResourceValue(SessionContext.useContext())
  const resp = useWatchStateRpc(
    useCallback(
      (req: WatchSharedObjectHealthRequest, signal: AbortSignal) =>
        session?.watchSharedObjectHealth(req, signal) ?? null,
      [session],
    ),
    { sharedObjectId },
    WatchSharedObjectHealthRequest.equals,
    WatchSharedObjectHealthResponse.equals,
  )
  return resp?.health
}

// SyncChoice is the Merge or One order radio pair. One order appoints the
// provider or this device, whichever the choices offer.
function SyncChoice({
  sequencer,
  choices,
  disabled,
  onChoose,
}: {
  sequencer: SpaceSequencer
  choices: SpaceSequencer[]
  disabled: boolean
  onChoose: (sequencer: SpaceSequencer) => void
}) {
  const merged = sequencer === SpaceSequencer.SpaceSequencer_MERGE
  const oneOrder = choices.find(
    (c) =>
      c === SpaceSequencer.SpaceSequencer_PROVIDER ||
      c === SpaceSequencer.SpaceSequencer_THIS_DEVICE,
  )
  return (
    <SettingsChoices label="How edits sync">
      <SettingsChoice
        selected={merged}
        onSelect={() => onChoose(SpaceSequencer.SpaceSequencer_MERGE)}
        disabled={disabled || merged}
        label="Merge"
        description="Everyone edits at once, online or offline."
      />
      <SettingsChoice
        selected={!merged}
        onSelect={() => oneOrder && onChoose(oneOrder)}
        disabled={disabled || !merged || !oneOrder}
        label="One order"
        description={oneOrderDescription(merged ? oneOrder : sequencer)}
      />
    </SettingsChoices>
  )
}

// SyncStatus says what the selected choice leaves open and how many edits wait
// for their place in the order, or which way the Space is switching to while a change is pending.
function SyncStatus({
  state,
  sequencer,
  switching,
  unordered,
}: {
  state: SpaceSharingState
  sequencer: SpaceSequencer
  switching: boolean
  unordered: number
}) {
  const merged = sequencer === SpaceSequencer.SpaceSequencer_MERGE
  const status = sequencerStatus(state, sequencer)
  if (switching) {
    return (
      <p className="text-foreground-alt text-xs" role="status">
        {switchingStatus(sequencer)}
      </p>
    )
  }
  return (
    <>
      {status && <p className="text-foreground-alt text-xs">{status}</p>}
      {!merged && unordered > 0 && (
        <p className="text-warning text-xs">
          {unordered === 1
            ? '1 edit is waiting to be put in order.'
            : `${unordered} edits are waiting to be put in order.`}
        </p>
      )}
    </>
  )
}

// TechnicalDetails shows the sequencer terms behind the plain wording, while
// the technical details choice is on.
function TechnicalDetails({
  merged,
  peerId,
}: {
  merged: boolean
  peerId?: string
}) {
  return (
    <div className="space-y-1">
      <p className="text-foreground-alt/60 text-xs leading-relaxed">
        {merged
          ? 'No sequencer is appointed. Each operation becomes stable once every device has acknowledged it.'
          : 'The sequencer signs a position for each operation. Operations with a position are stable.'}
      </p>
      {peerId && (
        <FactList>
          <FactRow label="Sequencer peer ID" value={peerId} />
        </FactList>
      )}
    </div>
  )
}

// TakeOverDialog confirms making this device the main device.
function TakeOverDialog({
  takeOver,
  pending,
  onCancel,
  onConfirm,
}: {
  takeOver: TakeOver | null
  pending: boolean
  onCancel: () => void
  onConfirm: () => void
}) {
  return (
    <Dialog open={!!takeOver} onOpenChange={(open) => !open && onCancel()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{takeOver?.title}</DialogTitle>
          <DialogDescription>{takeOver?.description}</DialogDescription>
        </DialogHeader>
        <DialogFooter>
          <Button
            size="sm"
            variant="ghost"
            onClick={onCancel}
            disabled={pending}
          >
            Cancel
          </Button>
          <Button size="sm" onClick={onConfirm} disabled={pending}>
            {takeOver?.confirm}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// oneOrderDescription says who puts the edits in order under One order.
function oneOrderDescription(who: SpaceSequencer | undefined): string {
  switch (who) {
    case SpaceSequencer.SpaceSequencer_PROVIDER:
      return 'Spacewave Cloud puts every edit in order.'
    case SpaceSequencer.SpaceSequencer_THIS_DEVICE:
      return 'This device puts every edit in order.'
    case SpaceSequencer.SpaceSequencer_OTHER_DEVICE:
      return 'The main device puts every edit in order.'
    default:
      return 'One device puts every edit in order.'
  }
}

// sequencerStatus says what the selected choice leaves open: which device is
// the main one, or what makes an edit final. It is empty when the choice
// already says it all.
function sequencerStatus(
  state: SpaceSharingState,
  sequencer: SpaceSequencer,
): string {
  switch (sequencer) {
    case SpaceSequencer.SpaceSequencer_PROVIDER:
      return ''
    case SpaceSequencer.SpaceSequencer_THIS_DEVICE:
      return 'Keep this device online so edits become final.'
    case SpaceSequencer.SpaceSequencer_OTHER_DEVICE:
      return `${deviceName(state, state.sequencerPeerId ?? '', 'The main device')} is the main device.`
    default:
      return 'An edit is final once every device has it.'
  }
}

// switchingStatus says which way the Space is switching to.
function switchingStatus(to: SpaceSequencer): string {
  switch (to) {
    case SpaceSequencer.SpaceSequencer_MERGE:
      return 'Switching to Merge…'
    case SpaceSequencer.SpaceSequencer_THIS_DEVICE:
      return 'Making this the main device…'
    default:
      return 'Switching to One order…'
  }
}
