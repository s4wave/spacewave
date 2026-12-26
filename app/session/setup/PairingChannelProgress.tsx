import { useEffect, useState } from 'react'
import { LuLink } from 'react-icons/lu'

import { PairingStatus } from '@s4wave/sdk/session/session.pb.js'

import { PhaseChecklist } from './PhaseChecklist.js'
import { SetupStep, SetupStepHeader } from './SetupStep.js'

const pairingPhaseLabels = [
  'Reach your other device',
  'Encrypt the connection',
  'Prepare the emoji check',
]
const PAIRING_STALL_TIMEOUT_MS = 10_000

export interface PairingChannelProgressProps {
  status?: PairingStatus
  stallTimeoutMs?: number
}

function getPairingProgress(status: PairingStatus) {
  switch (status) {
    case PairingStatus.PairingStatus_PEER_CONNECTED:
      return { completed: 1, active: 1 }
    case PairingStatus.PairingStatus_VERIFYING_EMOJI:
    case PairingStatus.PairingStatus_WAITING_FOR_REMOTE_CONFIRM:
      return { completed: 2, active: 2 }
    case PairingStatus.PairingStatus_VERIFIED:
    case PairingStatus.PairingStatus_BOTH_CONFIRMED:
      return { completed: pairingPhaseLabels.length, active: null }
    default:
      return { completed: 0, active: 0 }
  }
}

// PairingChannelProgress renders the current channel setup state from the
// pairing status stream before pairing can show the verification phrase.
export function PairingChannelProgress({
  status = PairingStatus.PairingStatus_WAITING_FOR_PEER,
  stallTimeoutMs = PAIRING_STALL_TIMEOUT_MS,
}: PairingChannelProgressProps) {
  const progress = getPairingProgress(status)
  const phases = pairingPhaseLabels.map((label, index) => ({
    label,
    done: index < progress.completed,
    active: index === progress.active,
  }))
  const [stalledKey, setStalledKey] = useState<string | null>(null)
  const activeKey =
    progress.active === null
      ? null
      : `${status}:${progress.active}:${stallTimeoutMs}`
  const stalled = activeKey !== null && stalledKey === activeKey

  useEffect(() => {
    if (activeKey === null) return
    const timeout = window.setTimeout(
      () => setStalledKey(activeKey),
      stallTimeoutMs,
    )
    return () => window.clearTimeout(timeout)
  }, [activeKey, stallTimeoutMs])

  return (
    <SetupStep>
      <SetupStepHeader icon={<LuLink />} title="Connecting your devices">
        <p role="status">
          {stalled
            ? 'This is taking longer than usual.'
            : 'Keep Spacewave open on both.'}
        </p>
      </SetupStepHeader>
      <PhaseChecklist phases={phases} className="px-0" />
    </SetupStep>
  )
}
