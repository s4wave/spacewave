import { useState } from 'react'
import { LuCamera, LuLink } from 'react-icons/lu'

import { toast } from '@s4wave/web/ui/toast.js'
import type { Session } from '@s4wave/sdk/session/session.js'

import { LinkDeviceBackButton } from './LinkDeviceBackButton.js'
import { PairingCodeInput } from './PairingCodeInput.js'
import { pairingErrorMessage } from './pairing-copy.js'
import { QRScannerModal } from './QRScannerModal.js'
import {
  SetupStep,
  SetupStepActions,
  SetupStepButton,
  SetupStepError,
  SetupStepHeader,
} from './SetupStep.js'

// extractCodeFromQR extracts a pairing code from a QR-encoded URL or raw code string.
function extractCodeFromQR(decoded: string): string | null {
  const urlMatch = decoded.match(/#\/pair\/([A-Za-z0-9]{8})/)
  if (urlMatch) return urlMatch[1].toUpperCase()
  const cleaned = decoded.replace(/[^A-Za-z0-9]/g, '')
  if (cleaned.length === 8) return cleaned.toUpperCase()
  return null
}

export interface EnterCodeStepProps {
  session: Session | null | undefined
  onRemotePeerResolved: (peerId: string) => void
  onBack: () => void
}

// EnterCodeStep completes pairing with a code typed, pasted, or scanned from
// the other device.
export function EnterCodeStep({
  session,
  onRemotePeerResolved,
  onBack,
}: EnterCodeStepProps) {
  const [code, setCode] = useState('')
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [scanning, setScanning] = useState(false)

  const handleSubmit = async () => {
    if (!session || loading || code.length < 8) return
    setLoading(true)
    setError(null)
    try {
      const remotePeerId = await session.completePairing({
        code,
        offerCurrentAccount: true,
      })
      if (remotePeerId) {
        onRemotePeerResolved(remotePeerId)
      }
    } catch (err) {
      const message =
        err instanceof Error ? err.message : 'Failed to complete pairing'
      setError(pairingErrorMessage(message))
      // Surface the error via toast too: a failed submit can re-render or
      // navigate the settings pane away from this card before the inline error
      // is seen.
      toast.error(pairingErrorMessage(message))
    } finally {
      setLoading(false)
    }
  }

  const handleDecoded = (decoded: string) => {
    const scanned = extractCodeFromQR(decoded)
    if (!scanned) return false
    setCode(scanned)
    setScanning(false)
    return true
  }

  return (
    <SetupStep>
      {scanning && (
        <QRScannerModal
          title="Scan QR code"
          hint="Point your camera at the QR code on your other device."
          containerId="qr-scanner-container"
          qrboxSize={200}
          onDecoded={handleDecoded}
          onClose={() => setScanning(false)}
        />
      )}

      <SetupStepHeader icon={<LuLink />} title="Pair another device">
        <p>Enter the code shown on your other device.</p>
      </SetupStepHeader>

      <div className="space-y-3">
        <PairingCodeInput
          value={code}
          onChange={setCode}
          onSubmit={() => void handleSubmit()}
          disabled={loading}
        />
        <div className="flex justify-center">
          <SetupStepButton
            rank="quiet"
            icon={<LuCamera aria-hidden />}
            label="Scan QR code"
            className="flex-none"
            onClick={() => setScanning(true)}
          />
        </div>
      </div>

      {error && <SetupStepError>{error}</SetupStepError>}

      <SetupStepActions>
        <LinkDeviceBackButton onClick={onBack} />
        <SetupStepButton
          rank="primary"
          icon={<LuLink aria-hidden />}
          label="Connect"
          busy={loading}
          disabled={loading || code.length < 8 || !session}
          onClick={() => void handleSubmit()}
        />
      </SetupStepActions>
    </SetupStep>
  )
}
