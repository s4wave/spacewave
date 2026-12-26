import { useState } from 'react'
import { LuLink } from 'react-icons/lu'

import type { Session } from '@s4wave/sdk/session/session.js'

import { DirectAnswerFields } from './DirectAnswerFields.js'
import { LinkDeviceBackButton } from './LinkDeviceBackButton.js'
import { extractDirectOffer } from './pairing-code.js'
import { QRScannerModal } from './QRScannerModal.js'
import {
  SetupStep,
  SetupStepActions,
  SetupStepButton,
  SetupStepError,
} from './SetupStep.js'
import { usePairingWatch } from './usePairingWatch.js'

export interface DirectAnswerStepProps {
  session: Session | null | undefined
  onRemotePeerResolved: (peerId: string) => void
  onBack: () => void
}

// DirectAnswerStep accepts an offer (via QR scan or paste), generates an
// answer, and displays it for the offerer to paste back.
export function DirectAnswerStep({
  session,
  onRemotePeerResolved,
  onBack,
}: DirectAnswerStepProps) {
  const [offerInput, setOfferInput] = useState('')
  const [answerPayload, setAnswerPayload] = useState<string | null>(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [scanning, setScanning] = useState(false)

  const handleAcceptOffer = async (payload: string) => {
    if (!session || !payload.trim()) return
    setLoading(true)
    setError(null)
    try {
      const resp = await session.acceptLocalPairingOffer(payload.trim(), true)
      setAnswerPayload(resp.answerPayload ?? null)
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to accept offer')
    } finally {
      setLoading(false)
    }
  }

  const handleDecoded = (decoded: string) => {
    setScanning(false)
    const payload = extractDirectOffer(decoded)
    setOfferInput(payload)
    void handleAcceptOffer(payload)
    return true
  }

  // Watch pairing status for a peer connection after the answer is shared.
  usePairingWatch({
    session,
    enabled: !!answerPayload,
    reportFailures: false,
    streamFailure: 'Direct connection failed',
    onPeerResolved: onRemotePeerResolved,
    onFailure: setError,
  })

  return (
    <SetupStep>
      {scanning && (
        <QRScannerModal
          title="Scan QR code"
          hint="Point your camera at the QR code on your other device."
          containerId="direct-qr-scanner-container"
          qrboxSize={250}
          onDecoded={handleDecoded}
          onClose={() => setScanning(false)}
        />
      )}

      <DirectAnswerFields
        offerInput={offerInput}
        onOfferInput={setOfferInput}
        answerPayload={answerPayload}
        onScan={() => setScanning(true)}
      />

      {error && <SetupStepError>{error}</SetupStepError>}

      <SetupStepActions>
        <LinkDeviceBackButton onClick={onBack} />
        {!answerPayload && (
          <SetupStepButton
            rank="primary"
            icon={<LuLink aria-hidden />}
            label="Accept offer"
            busy={loading}
            disabled={loading || !offerInput.trim() || !session}
            onClick={() => void handleAcceptOffer(offerInput)}
          />
        )}
      </SetupStepActions>
    </SetupStep>
  )
}
