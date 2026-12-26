import { useCallback, useEffect, useId, useState } from 'react'
import { LuLink, LuWifi } from 'react-icons/lu'

import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'
import type { Session } from '@s4wave/sdk/session/session.js'

import { CopyablePayloadField } from './CopyablePayloadField.js'
import { LinkDeviceBackButton } from './LinkDeviceBackButton.js'
import { PairingQRCode } from './PairingQRCode.js'
import { PayloadInput } from './PayloadInput.js'
import {
  SetupStep,
  SetupStepActions,
  SetupStepButton,
  SetupStepError,
  SetupStepHeader,
} from './SetupStep.js'

export interface DirectOfferStepProps {
  session: Session | null | undefined
  onRemotePeerResolved: (peerId: string) => void
  onBack: () => void
}

// DirectOfferStep generates a local pairing offer and displays it as a QR
// code and copyable string. After the user pastes back the answerer's payload,
// the component completes the WebRTC connection and transitions to
// verification.
export function DirectOfferStep({
  session,
  onRemotePeerResolved,
  onBack,
}: DirectOfferStepProps) {
  const [offerPayload, setOfferPayload] = useState<string | null>(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [answerInput, setAnswerInput] = useState('')
  const responseId = useId()
  const [accepting, setAccepting] = useState(false)

  // Generate the offer on mount.
  const generateOffer = useCallback(async () => {
    if (!session) return
    setLoading(true)
    setError(null)
    try {
      const resp = await session.createLocalPairingOffer()
      setOfferPayload(resp.offerPayload ?? null)
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to create offer')
    } finally {
      setLoading(false)
    }
  }, [session])

  useEffect(() => {
    queueMicrotask(() => {
      void generateOffer()
    })
  }, [generateOffer])

  const handleAcceptAnswer = async () => {
    if (!session || !answerInput.trim()) return
    setAccepting(true)
    setError(null)
    try {
      const resp = await session.acceptLocalPairingAnswer(answerInput.trim())
      if (resp.remotePeerId) {
        onRemotePeerResolved(resp.remotePeerId)
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to accept answer')
    } finally {
      setAccepting(false)
    }
  }

  return (
    <SetupStep>
      <SetupStepHeader icon={<LuWifi />} title="Connect directly">
        <p>Scan this on your other device, or copy the text to it.</p>
      </SetupStepHeader>

      <div className="flex min-h-60 flex-col items-center justify-center gap-4">
        {loading && <Spinner size="lg" variant="muted" />}
        {!loading && offerPayload && (
          <>
            <PairingQRCode payload={offerPayload} alt="Direct pairing QR" />
            <CopyablePayloadField value={offerPayload} label="Offer" />
          </>
        )}
      </div>

      {offerPayload && (
        <div className="space-y-2">
          <label
            htmlFor={responseId}
            className="text-foreground block text-sm font-medium"
          >
            Response from the other device
          </label>
          <PayloadInput
            value={answerInput}
            onChange={setAnswerInput}
            id={responseId}
            placeholder="Paste the response…"
          />
        </div>
      )}

      {error && <SetupStepError>{error}</SetupStepError>}

      <SetupStepActions>
        <LinkDeviceBackButton onClick={onBack} />
        <SetupStepButton
          rank="primary"
          icon={<LuLink aria-hidden />}
          label="Connect"
          busy={accepting}
          disabled={accepting || !answerInput.trim() || !session}
          onClick={() => void handleAcceptAnswer()}
        />
      </SetupStepActions>
    </SetupStep>
  )
}
