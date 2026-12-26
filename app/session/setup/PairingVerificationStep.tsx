import { useEffect, useEffectEvent, useState } from 'react'
import { LuCheck, LuCircleAlert, LuShieldCheck, LuX } from 'react-icons/lu'
import { useRetryWithAbort } from '@aptre/bldr-react'

import {
  PairingStatus,
  type WatchPairingStatusResponse,
} from '@s4wave/sdk/session/session.pb.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import { AccountOutcome } from '@s4wave/core/pairing/pairing.pb.js'
import { pairingStatusIsTerminalFailure } from '@s4wave/app/loading/status/pairing.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'
import { PairingChannelProgress } from './PairingChannelProgress.js'
import { PairingAccountChoice } from './PairingAccountChoice.js'
import {
  SetupStep,
  SetupStepActions,
  SetupStepButton,
  SetupStepHeader,
  VerificationEmoji,
} from './SetupStep.js'

interface PairingVerificationStepProps {
  session: Session | null | undefined
  onContinue: () => void
  onAbort: () => void
}

// usePairingStatus follows the session's pairing status until it reaches a
// terminal failure or both devices confirm. It returns the latest snapshot and
// the failure message, which setError also sets for local failures.
function usePairingStatus(session: Session | null | undefined) {
  const [snapshot, setSnapshot] = useState<WatchPairingStatusResponse>()
  const [error, setError] = useState<string>()

  useRetryWithAbort(
    async (signal) => {
      if (!session) return
      try {
        for await (const next of session.watchPairingStatus(signal)) {
          if (signal.aborted) return
          setSnapshot(next)
          if (pairingStatusIsTerminalFailure(next.status)) {
            setError(next.errorMessage || 'Pairing failed')
            return
          }
          if (next.status === PairingStatus.PairingStatus_BOTH_CONFIRMED) {
            return
          }
        }
      } catch (cause) {
        if (!signal.aborted) {
          setError(
            cause instanceof Error
              ? cause.message
              : 'Pairing connection closed',
          )
        }
      }
    },
    undefined,
    [session],
  )

  return { snapshot, error, setError }
}

// PairingVerificationStep presents the selected account and follows the provider's
// bilateral approval and enrollment operation across every pairing entry point.
export function PairingVerificationStep({
  session,
  onContinue,
  onAbort,
}: PairingVerificationStepProps) {
  const { snapshot, error, setError } = usePairingStatus(session)
  const [submitted, setSubmitted] = useState(false)
  const continuePairing = useEffectEvent(onContinue)

  useEffect(() => {
    if (snapshot?.status === PairingStatus.PairingStatus_BOTH_CONFIRMED) {
      continuePairing()
    }
  }, [snapshot?.status])

  const confirm = async (approved: boolean) => {
    if (!session || submitted) return
    setSubmitted(true)
    try {
      await session.confirmSASMatch(approved)
      if (!approved) onAbort()
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : 'Confirmation failed')
      setSubmitted(false)
    }
  }

  if (
    snapshot?.status === PairingStatus.PairingStatus_SELECTING_ACCOUNT &&
    snapshot.choice &&
    !error
  ) {
    return (
      <PairingAccountChoice
        choice={snapshot.choice}
        receiving={snapshot.receiving ?? false}
        onChoose={async (outcome) => {
          if (!session) throw new Error('Pairing Session is unavailable')
          await session.selectPairingAccount(outcome)
        }}
        onAbort={() => void confirm(false)}
      />
    )
  }

  if (error) {
    return (
      <SetupStep>
        <SetupStepHeader
          icon={<LuCircleAlert />}
          tone="error"
          title="Pairing failed"
        >
          <p role="alert">{error}</p>
        </SetupStepHeader>
        <SetupStepActions>
          <SetupStepButton label="Try again" onClick={onAbort} />
        </SetupStepActions>
      </SetupStep>
    )
  }

  return (
    <PairingVerification
      snapshot={snapshot}
      submitted={submitted}
      onConfirm={(approved) => void confirm(approved)}
    />
  )
}

// describePairing returns the heading, instructions, and account summary for a
// pairing snapshot. submitted marks that this device has already confirmed.
function describePairing(
  snapshot: WatchPairingStatusResponse | undefined,
  submitted: boolean,
) {
  const enrolling = snapshot?.status === PairingStatus.PairingStatus_ENROLLING
  const waiting =
    submitted ||
    snapshot?.status === PairingStatus.PairingStatus_WAITING_FOR_REMOTE_CONFIRM
  const accountName = snapshot?.accountName || 'this account'
  const remoteName = snapshot?.remoteLabel || 'the other device'
  const outcome = snapshot?.choice?.outcome
  const merging =
    outcome === AccountOutcome.AccountOutcome_MERGE_INTO_OFFERED ||
    outcome === AccountOutcome.AccountOutcome_MERGE_INTO_RECEIVING
  const source =
    outcome === AccountOutcome.AccountOutcome_MERGE_INTO_OFFERED
      ? snapshot?.choice?.receivingAccount
      : snapshot?.choice?.offeredAccount

  let summary = `Allow ${remoteName} to access ${accountName}. Other accounts stay separate.`
  if (merging) {
    summary = `Merge ${source?.displayName || 'the other account'} into ${accountName}. Move its Spaces and Sessions, keeping ${accountName}'s settings and storage provider.`
  } else if (snapshot?.receiving) {
    summary = `Add ${accountName} to this device. Other accounts stay separate.`
  }

  if (enrolling && merging) {
    return {
      busy: true,
      summary,
      heading: 'Merging accounts',
      body: 'Moving your Spaces. The originals stay until every one has arrived.',
    }
  }
  if (enrolling) {
    return {
      busy: true,
      summary,
      heading: 'Connecting account',
      body: 'Preparing your Spaces.',
    }
  }
  if (waiting) {
    return {
      busy: true,
      summary,
      heading: 'Waiting for other device',
      body: 'Confirm the same emoji on the other device.',
    }
  }
  return {
    busy: false,
    summary,
    heading: 'Do the emoji match?',
    body: 'Compare them with your other device.',
  }
}

// PairingVerification shows the verification emoji and the confirm actions, or
// a spinner while enrollment or the other device is pending.
function PairingVerification({
  snapshot,
  submitted,
  onConfirm,
}: {
  snapshot: WatchPairingStatusResponse | undefined
  submitted: boolean
  onConfirm: (approved: boolean) => void
}) {
  const { busy, summary, heading, body } = describePairing(snapshot, submitted)
  const emoji = snapshot?.emoji ?? []

  if (!busy && emoji.length === 0) {
    return <PairingChannelProgress status={snapshot?.status} />
  }

  return (
    <SetupStep>
      <SetupStepHeader
        icon={busy ? <Spinner /> : <LuShieldCheck />}
        title={heading}
      >
        <p>{body}</p>
      </SetupStepHeader>

      {emoji.length > 0 && <VerificationEmoji emoji={emoji} />}

      {snapshot?.accountId && (
        <p className="border-foreground/10 text-foreground border-t pt-4 text-center text-sm text-pretty break-words">
          {summary}
        </p>
      )}

      {!busy && (
        <SetupStepActions>
          <SetupStepButton
            icon={<LuX aria-hidden />}
            label="No, abort"
            onClick={() => onConfirm(false)}
          />
          <SetupStepButton
            rank="primary"
            icon={<LuCheck aria-hidden />}
            label="Yes, they match"
            onClick={() => onConfirm(true)}
          />
        </SetupStepActions>
      )}
    </SetupStep>
  )
}
