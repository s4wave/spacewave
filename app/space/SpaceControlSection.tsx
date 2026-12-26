import { useCallback, useState } from 'react'
import { LuCheck, LuHourglass } from 'react-icons/lu'

import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { SOConfigChangeType } from '@s4wave/core/sobject/sobject.pb.js'
import {
  SpaceControl,
  SpaceSequencer,
  type SpaceGroupChange,
  type SpaceSharingState,
} from '@s4wave/sdk/space/space.pb.js'
import { ViewerSectionHeading } from '@s4wave/web/object/ViewerNotice.js'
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
  SettingsBlock,
  SettingsCard,
  SettingsChoice,
  SettingsChoices,
  SettingsRow,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'
import { toast } from '@s4wave/web/ui/toast.js'

import { useShowTechnicalDetails } from './useShowTechnicalDetails.js'

// SpaceControlSection shows who controls the Space, the owner or the group,
// and the changes waiting for the group to agree. An owner hands control to
// the group. Under group control each voter asks for changes and agrees to
// the changes others asked for. The voting terms show in place while the
// technical details choice is on.
export function SpaceControlSection() {
  const { spaceSharingState } = SpaceContainerContext.useContext()
  const space = useResourceValue(SpaceContext.useContext())
  const [pending, setPending] = useState(false)
  const [confirmGroup, setConfirmGroup] = useState(false)
  const [showDetails] = useShowTechnicalDetails()

  const run = useCallback(
    async (failure: string, action: () => Promise<boolean | void>) => {
      setPending(true)
      try {
        if (await action()) {
          toast.info('Asked the group', {
            description: 'The change happens once enough members agree.',
          })
        }
      } catch (err) {
        toast.error(failure, {
          description: err instanceof Error ? err.message : String(err),
        })
      } finally {
        setPending(false)
      }
    },
    [],
  )

  const choose = useCallback(
    (control: SpaceControl) =>
      run("Couldn't change who controls the Space", async () => {
        if (!space) return
        const resp = await space.setSpaceControl(control)
        setConfirmGroup(false)
        return !!resp.awaitingGroup
      }),
    [run, space],
  )

  const agree = useCallback(
    (hash: Uint8Array) =>
      run("Couldn't agree to the change", async () => {
        await space?.approveSpaceChange(hash)
      }),
    [run, space],
  )

  const control =
    spaceSharingState?.control ?? SpaceControl.SpaceControl_UNKNOWN
  if (!spaceSharingState || control === SpaceControl.SpaceControl_UNKNOWN)
    return null

  const group = control === SpaceControl.SpaceControl_GROUP
  const canSet = !!spaceSharingState.canSetControl && !pending
  const changes = spaceSharingState.groupChanges ?? []

  return (
    <SettingsSection title="Who controls the Space">
      <SettingsCard>
        <SettingsChoices label="Who controls the Space">
          <SettingsChoice
            selected={!group}
            onSelect={() => void choose(SpaceControl.SpaceControl_OWNER)}
            disabled={!canSet || !group}
            label="The owner"
            description="The owner changes members and settings."
          />
          <SettingsChoice
            selected={group}
            onSelect={() => setConfirmGroup(true)}
            disabled={!canSet || group}
            label="The group"
            description="No one changes members or settings alone, including the owner."
          />
        </SettingsChoices>
        <SettingsBlock>
          <div className="space-y-2">
            <p className="text-foreground-alt text-xs leading-relaxed">
              {controlStatus(spaceSharingState)}
            </p>
            {showDetails && (
              <p className="text-foreground-alt/60 text-xs leading-relaxed">
                {technicalDetails(spaceSharingState)}
              </p>
            )}
          </div>
        </SettingsBlock>
      </SettingsCard>
      {group && changes.length !== 0 && (
        <GroupChanges
          state={spaceSharingState}
          changes={changes}
          canAgree={!!spaceSharingState.canVote && !pending}
          onAgree={(hash) => void agree(hash)}
        />
      )}
      <Dialog
        open={confirmGroup}
        onOpenChange={(open) => !open && setConfirmGroup(false)}
      >
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Hand control to the group?</DialogTitle>
            <DialogDescription>
              From now on no one, including you, changes members or settings
              alone. Each change needs more than two thirds of the members to
              agree, and so does giving control back to the owner.
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button
              size="sm"
              variant="ghost"
              onClick={() => setConfirmGroup(false)}
              disabled={pending}
            >
              Cancel
            </Button>
            <Button
              size="sm"
              onClick={() => void choose(SpaceControl.SpaceControl_GROUP)}
              disabled={pending}
            >
              Hand control to the group
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </SettingsSection>
  )
}

// GroupChanges lists the changes waiting for the group as a card of rows,
// each with how many votes it has and a way for the viewer to agree.
function GroupChanges({
  state,
  changes,
  canAgree,
  onAgree,
}: {
  state: SpaceSharingState
  changes: SpaceGroupChange[]
  canAgree: boolean
  onAgree: (hash: Uint8Array) => void
}) {
  const quorum = state.quorumWeight ?? 0n
  return (
    <section className="mt-3 space-y-1" data-testid="space-group-changes">
      <ViewerSectionHeading
        icon={<LuHourglass />}
        count={changes.length}
        inset="none"
        ruled={false}
      >
        Waiting for the group
      </ViewerSectionHeading>
      <SettingsCard>
        {changes.map((change) => (
          <SettingsRow
            key={hashKey(change.hash)}
            title={describeChange(state, change)}
            wrapTitle
            description={`${change.weight ?? 0n} of ${quorum} votes so far`}
            action={
              change.viewerAgreed ? (
                <span className="text-foreground-alt flex items-center gap-1 text-xs">
                  <LuCheck aria-hidden className="size-3.5" />
                  You agreed
                </span>
              ) : (
                canAgree &&
                change.hash && (
                  <DashboardButton
                    icon={<LuCheck aria-hidden className="size-3.5" />}
                    onClick={() => change.hash && onAgree(change.hash)}
                    className="w-full justify-center"
                  >
                    Agree
                  </DashboardButton>
                )
              )
            }
          />
        ))}
      </SettingsCard>
    </section>
  )
}

// technicalDetails says the voting terms behind the plain wording.
function technicalDetails(state: SpaceSharingState): string {
  if (state.control !== SpaceControl.SpaceControl_GROUP)
    return 'Owner control: any owner device signs control records and checkpoints alone.'
  return `Group control: voters decide each control record and checkpoint in rounds. A decision needs precommits from more than two thirds of the voting weight, ${state.quorumWeight ?? 0n} of ${state.totalWeight ?? 0n}. Each member's first writing device votes.`
}

// controlStatus says what a change needs now.
function controlStatus(state: SpaceSharingState): string {
  if (state.control !== SpaceControl.SpaceControl_GROUP)
    return 'An owner can change members and settings at any time.'
  const quorum = state.quorumWeight ?? 0n
  const total = state.totalWeight ?? 0n
  const needs =
    quorum === total
      ? 'Every change needs every member to agree.'
      : `Every change needs ${quorum} of ${total} votes.`
  return state.canVote ? `${needs} You have a vote.` : needs
}

// describeChange says in everyday words what a waiting change does. The voter
// who proposes a change picks its type, and nothing checks the type against the
// change, so every effect is named whatever the type claims. The one that can
// take control without a vote comes first.
function describeChange(
  state: SpaceSharingState,
  change: SpaceGroupChange,
): string {
  const effects: string[] = []
  if (change.replacesRecovery)
    effects.push(
      'Use new recovery shares, which can take control without a vote',
    )
  if (change.control === SpaceControl.SpaceControl_OWNER)
    effects.push('Give control back to the owner')
  if (change.changesRights) effects.push('Change who votes or manages members')
  if (change.addedPeerIds?.length)
    effects.push(`Add ${names(state, change.addedPeerIds, 'a new member')}`)
  if (change.removedPeerIds?.length)
    effects.push(`Remove ${names(state, change.removedPeerIds, 'a member')}`)
  if (
    change.changeType ===
      SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_SET_SEQUENCER ||
    (change.sequencer ?? 0) !== (state.sequencer ?? 0)
  )
    effects.push(sequencerChange(change.sequencer))
  const claim = describeClaim(change, effects.length !== 0)
  if (claim) effects.push(claim)
  return effects.join('. ')
}

// describeClaim says what a change's type claims, or nothing when the effects
// already named say it.
function describeClaim(change: SpaceGroupChange, named: boolean): string {
  switch (change.changeType) {
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_ADD_PARTICIPANT:
      return change.addedPeerIds?.length ? '' : 'Add a new member'
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_REMOVE_PARTICIPANT:
      return change.removedPeerIds?.length ? '' : 'Remove a member'
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_SET_CONTROL:
      return named ? '' : 'Change who votes'
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_SET_SEQUENCER:
      return ''
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_TRANSFER_OWNERSHIP:
      return 'Change the owner'
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_ADD_INVITE:
      return 'Create an invite'
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_REVOKE_INVITE:
      return 'Cancel an invite'
    case SOConfigChangeType.SO_CONFIG_CHANGE_TYPE_SET_ROSTER:
      return 'Change which devices the Space waits for'
    default:
      return 'Change the Space settings'
  }
}

// sequencerChange says how edits sync after a waiting change.
function sequencerChange(sequencer: SpaceSequencer | undefined): string {
  switch (sequencer) {
    case SpaceSequencer.SpaceSequencer_MERGE:
      return 'Merge edits'
    case SpaceSequencer.SpaceSequencer_PROVIDER:
      return 'Put edits in order through Spacewave Cloud'
    case SpaceSequencer.SpaceSequencer_THIS_DEVICE:
      return 'Make this device the main device'
    default:
      return 'Change the main device'
  }
}

// names lists the members whose devices are peerIds, each once, or fallback
// when none is a member.
function names(
  state: SpaceSharingState,
  peerIds: string[] | undefined,
  fallback: string,
): string {
  const found = new Set<string>()
  for (const peerId of peerIds ?? []) {
    const info = state.participantInfo?.find((p) => p.peerIds?.includes(peerId))
    if (!info) continue
    found.add(
      info.isSelf ? 'you' : info.entityId || info.accountId || 'a member',
    )
  }
  if (found.size === 0) return fallback
  return [...found].join(', ')
}

// hashKey renders a change hash as a stable React key.
function hashKey(hash: Uint8Array | undefined): string {
  return Array.from(hash ?? [], (b) => b.toString(16).padStart(2, '0')).join('')
}
