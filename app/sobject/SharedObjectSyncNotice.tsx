import { useEffect, useEffectEvent, useId, useState } from 'react'

import type {
  SharedObjectHealth,
  SORejectedEdit,
  SOReplayState,
} from '@s4wave/core/sobject/sobject.pb.js'
import { toast } from '@s4wave/web/ui/toast.js'

// SharedObjectSyncNotice presents peer recovery, rejected edits, a wrong
// checkpoint and a replay that is not caught up without interrupting local
// content. SharedObjectSyncNotice.tla specifies the replay notice.
export function SharedObjectSyncNotice({
  health,
  onReviewPlugins,
}: {
  health?: SharedObjectHealth
  // onReviewPlugins opens the settings where the person approves a plugin.
  onReviewPlugins?: () => void
}) {
  const id = useId()
  const recovery = (health?.syncRecoveryPeerIds?.length ?? 0) > 0
  const denied = (health?.syncDeniedPeerIds?.length ?? 0) > 0
  const mismatch =
    health?.checkpoint_mismatch_presence?.case === 'checkpointMismatch'
  const opening = health?.replay?.state?.case === 'opening'
  const openingShown = useOpeningShown(opening)
  const { title: waitTitle, description: waitDescription } =
    describeReplay(health?.replay, openingShown) ?? {}
  const needsApproval =
    health?.replay?.state?.case === 'waiting' &&
    health.replay.state.value.state?.case === 'approval'
  const review = useEffectEvent(() => onReviewPlugins?.())

  useEffect(() => {
    if (!recovery && !denied) return
    toast.warning('Direct sync needs attention', {
      id,
      description: recovery
        ? 'Update both devices. If sync still cannot reconnect, ask the owner for a new invite. You can keep using local content.'
        : 'A connected device declined to sync this Space. Ask the owner to confirm your access. You can keep using local content.',
      duration: Infinity,
      closeButton: true,
    })
    return () => {
      toast.dismiss(id)
    }
  }, [denied, id, recovery])

  useEffect(() => {
    if (!mismatch) return
    const mismatchID = id + ':checkpoint'
    toast.warning("This Space's history doesn't match this device", {
      id: mismatchID,
      description:
        "The owner's device saved a summary of this Space that differs from what this device worked out. Your content is still here. Ask the owner to check their device.",
      duration: Infinity,
      closeButton: true,
    })
    return () => {
      toast.dismiss(mismatchID)
    }
  }, [id, mismatch])

  useEffect(() => {
    if (!waitTitle) return
    const waitID = id + ':replay-wait'
    toast.info(waitTitle, {
      id: waitID,
      description: waitDescription,
      duration: Infinity,
      closeButton: true,
      action: needsApproval
        ? { label: 'Review', onClick: () => review() }
        : undefined,
    })
    return () => {
      toast.dismiss(waitID)
    }
  }, [id, needsApproval, waitDescription, waitTitle])

  return (health?.rejectedEdits ?? []).map((edit) => {
    const hash = opHashKey(edit.opHash)
    return (
      <RejectedEditNotice
        key={hash}
        id={id + ':' + hash}
        description={describeRejectedEdit(edit)}
      />
    )
  })
}

// RejectedEditNotice shows a dismissible toast for one rejected edit while the
// edit stays in the health.
function RejectedEditNotice({
  id,
  description,
}: {
  id: string
  description: string
}) {
  useEffect(() => {
    toast.warning("An edit didn't apply", {
      id,
      description,
      duration: Infinity,
      closeButton: true,
    })
    return () => {
      toast.dismiss(id)
    }
  }, [description, id])

  return null
}

// describeRejectedEdit says in plain words why an edit did not apply.
function describeRejectedEdit(edit: SORejectedEdit): string {
  if ((edit.lostToPeerIds?.length ?? 0) > 0) {
    return "Another member's change reached the Space first, so this edit no longer applies. Your other edits are kept."
  }
  return `This edit no longer applies because ${edit.reason || 'the Space rejected it'}. Your other edits are kept.`
}

// openingDelayMs is how long replay may open before the notice says so, so a
// Space that opens at once shows no notice.
const openingDelayMs = 2000

// useOpeningShown returns whether the notice shows the opening: once replay
// has been opening for openingDelayMs, until it leaves the opening.
function useOpeningShown(opening: boolean): boolean {
  const [prevOpening, setPrevOpening] = useState(opening)
  const [shown, setShown] = useState(false)
  if (prevOpening !== opening) {
    setPrevOpening(opening)
    if (!opening) setShown(false)
  }
  useEffect(() => {
    if (!opening) return
    const timer = setTimeout(() => setShown(true), openingDelayMs)
    return () => clearTimeout(timer)
  }, [opening])
  return opening && shown
}

// describeReplay says in plain words why this device's Space is read only,
// or returns undefined when replay is caught up or the opening is not shown
// yet.
function describeReplay(
  replay: SOReplayState | undefined,
  openingShown: boolean,
): { title: string; description: string } | undefined {
  const state = replay?.state
  if (state?.case === 'opening') {
    if (!openingShown) return undefined
    return {
      title: 'This Space is opening',
      description:
        'It is catching up with changes it already holds. Edits made now are saved once it opens.',
    }
  }
  if (state?.case !== 'waiting') return undefined
  const wait = state.value
  const later =
    'You are seeing the Space as it was before that change. It is read only until it catches up, so edits made now are not saved.'
  if (wait.state?.case === 'approval') {
    const plugins = wait.state.value.pluginIds ?? []
    const named = plugins.length > 0 ? plugins.join(', ') : 'a plugin'
    return {
      title: 'This Space needs a plugin approved',
      description: `A change here needs ${named}. Until you allow it, this Space is read only and edits are not saved.`,
    }
  }
  if (wait.state?.case === 'gap') {
    return {
      title: 'This Space is waiting for data it lacks',
      description: `A change in this Space refers to data this device has not received yet. ${later}`,
    }
  }
  if (wait.state?.case === 'upgrade') {
    return {
      title: 'This Space needs a newer Spacewave',
      description: `A change in this Space was made by a newer version of Spacewave than this device runs. Update Spacewave to continue. ${later}`,
    }
  }
  if (wait.state?.case === 'retry') {
    return {
      title: 'This Space is retrying a change',
      description: `A change in this Space failed on this device and is tried again shortly. ${later}`,
    }
  }
  return {
    title: 'This Space is waiting for an app it needs',
    description: `A change in this Space needs an app that has not started on this device yet. ${later}`,
  }
}

// opHashKey encodes an operation hash as lowercase hex.
function opHashKey(hash?: Uint8Array): string {
  return Array.from(hash ?? [], (b) => b.toString(16).padStart(2, '0')).join('')
}
