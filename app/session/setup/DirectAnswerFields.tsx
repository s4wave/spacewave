import { LuCamera, LuWifi } from 'react-icons/lu'

import { CopyablePayloadField } from './CopyablePayloadField.js'
import { PayloadInput } from './PayloadInput.js'
import {
  SetupStepButton,
  SetupStepHeader,
  SetupStepWaiting,
} from './SetupStep.js'

export interface DirectAnswerFieldsProps {
  offerInput: string
  onOfferInput: (value: string) => void
  // answerPayload is this device's response, once it accepted the offer.
  answerPayload: string | null
  onScan: () => void
}

// DirectAnswerFields is the answering half of a direct pairing: the offer to
// scan or paste, then the response to carry back. The setup wizard and the
// pairing page both draw it.
export function DirectAnswerFields({
  offerInput,
  onOfferInput,
  answerPayload,
  onScan,
}: DirectAnswerFieldsProps) {
  if (answerPayload) {
    return (
      <>
        <SetupStepHeader icon={<LuWifi />} title="Share this response">
          <p>Paste it on the other device.</p>
        </SetupStepHeader>
        <CopyablePayloadField value={answerPayload} label="Your response" />
        <SetupStepWaiting>Waiting for connection…</SetupStepWaiting>
      </>
    )
  }

  return (
    <>
      <SetupStepHeader icon={<LuWifi />} title="Connect directly">
        <p>Scan the other device’s QR code, or paste its offer.</p>
      </SetupStepHeader>
      <div className="space-y-3">
        <SetupStepButton
          icon={<LuCamera aria-hidden />}
          label="Scan QR code"
          className="w-full"
          onClick={onScan}
        />
        <PayloadInput
          value={offerInput}
          onChange={onOfferInput}
          label="Offer from the other device"
          placeholder="Paste the offer from the other device…"
        />
      </div>
    </>
  )
}
