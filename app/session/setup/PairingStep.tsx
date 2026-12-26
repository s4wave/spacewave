import { useCallback, useEffect, useEffectEvent, useRef, useState } from 'react'
import { LuCircleAlert, LuLink, LuRefreshCw } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'
import { useClock } from '@s4wave/web/hooks/useClock.js'
import { usePromise } from '@s4wave/web/hooks/usePromise.js'
import type { Session } from '@s4wave/sdk/session/session.js'

import { LinkDeviceBackButton } from './LinkDeviceBackButton.js'
import { PairingCodeChip } from './PairingCodeChip.js'
import { PairingQRCode } from './PairingQRCode.js'
import {
  SetupStep,
  SetupStepActions,
  SetupStepButton,
  SetupStepHeader,
  SetupStepWaiting,
} from './SetupStep.js'
import {
  PAIRING_CODE_INSTRUCTIONS,
  pairingErrorMessage,
} from './pairing-copy.js'
import { usePairingWatch } from './usePairingWatch.js'

const CODE_TTL_SECONDS = 600

// useCodeCountdown counts down the pairing code lifetime from the moment the
// code arrives, and calls onExpired once when the remaining lifetime reaches
// zero.
function useCodeCountdown(code: string | null, onExpired: () => void) {
  const now = useClock(1000, Boolean(code))
  const [started, setStarted] = useState<{
    code: string | null
    at: number
  }>(() => ({ code, at: now }))
  if (started.code !== code) {
    setStarted({ code, at: now })
  }
  const elapsed = code ? Math.max(0, Math.floor((now - started.at) / 1000)) : 0

  const secondsLeft = code
    ? Math.max(0, CODE_TTL_SECONDS - elapsed)
    : CODE_TTL_SECONDS

  const handleExpired = useEffectEvent(onExpired)
  const prevSecondsLeft = useRef(secondsLeft)
  useEffect(() => {
    if (prevSecondsLeft.current > 0 && secondsLeft === 0 && code) {
      handleExpired()
    }
    prevSecondsLeft.current = secondsLeft
  }, [secondsLeft, code])

  const mins = Math.floor(secondsLeft / 60)
  const secs = secondsLeft % 60
  return {
    secondsLeft,
    countdown: `${mins}:${secs.toString().padStart(2, '0')}`,
  }
}

export interface PairingStepProps {
  session: Session | null | undefined
  onRemotePeerResolved: (peerId: string) => void
  onBack: () => void
}

// PairingStep shows a pairing code for the other device to enter. Generating a
// new code remounts the code view, so each code starts with a fresh countdown
// and connection state.
export function PairingStep({
  session,
  onRemotePeerResolved,
  onBack,
}: PairingStepProps) {
  const [generation, setGeneration] = useState(0)

  return (
    <PairingCodeView
      key={generation}
      session={session}
      onRegenerateCode={() => setGeneration((n) => n + 1)}
      onRemotePeerResolved={onRemotePeerResolved}
      onBack={onBack}
    />
  )
}

interface PairingCodeViewProps extends PairingStepProps {
  onRegenerateCode: () => void
}

// PairingCodeView generates one pairing code and watches for the remote device
// to connect with it.
function PairingCodeView({
  session,
  onRegenerateCode,
  onRemotePeerResolved,
  onBack,
}: PairingCodeViewProps) {
  const generateCode = useCallback(
    (signal: AbortSignal) => session?.generatePairingCode(signal),
    [session],
  )
  const codeResult = usePromise(generateCode)
  const code = codeResult.data ?? null
  const loading = codeResult.loading
  const [connectionError, setConnectionError] = useState<string | null>(null)

  usePairingWatch({
    session,
    enabled: !!code,
    reportFailures: true,
    streamFailure: 'Lost the connection while waiting. Generate a new code.',
    onPeerResolved: onRemotePeerResolved,
    onFailure: setConnectionError,
  })
  const { secondsLeft, countdown } = useCodeCountdown(code, onRegenerateCode)

  const failure = connectionError
    ? { title: 'Pairing failed', reason: connectionError }
    : codeResult.error
      ? {
          title: 'Couldn’t make a code',
          reason: pairingErrorMessage(codeResult.error.message),
        }
      : null

  return (
    <SetupStep>
      {failure ? (
        <SetupStepHeader
          icon={<LuCircleAlert />}
          tone="error"
          title={failure.title}
        >
          <p role="alert">{failure.reason}</p>
        </SetupStepHeader>
      ) : (
        <>
          <SetupStepHeader
            icon={<LuLink />}
            title={PAIRING_CODE_INSTRUCTIONS.heading}
          >
            <p>{PAIRING_CODE_INSTRUCTIONS.hint}</p>
          </SetupStepHeader>
          <div className="flex min-h-66 flex-col items-center justify-center gap-4">
            {loading && <Spinner size="lg" variant="muted" />}
            {!loading && code && (
              <>
                <PairingCodeChip code={code} />
                <PairingQRCode payload={code} alt="Pairing QR code" />
              </>
            )}
          </div>
          {!loading && code && (
            <WaitingForConnection
              secondsLeft={secondsLeft}
              countdown={countdown}
            />
          )}
        </>
      )}

      <SetupStepActions>
        <LinkDeviceBackButton onClick={onBack} />
        <SetupStepButton
          icon={<LuRefreshCw aria-hidden />}
          label="Generate new code"
          disabled={loading}
          onClick={onRegenerateCode}
        />
      </SetupStepActions>
    </SetupStep>
  )
}

// WaitingForConnection shows the pending connection and the time the code has
// left. The clock stays outside the live line, so a screen reader is not read
// every second.
function WaitingForConnection({
  secondsLeft,
  countdown,
}: {
  secondsLeft: number
  countdown: string
}) {
  return (
    <div className="flex flex-wrap items-center justify-center gap-x-3 gap-y-1 text-xs">
      <SetupStepWaiting>Waiting for connection…</SetupStepWaiting>
      <span
        className={cn(
          'tabular-nums',
          secondsLeft <= 60 ? 'text-warning' : 'text-foreground-alt',
        )}
      >
        Expires in {countdown}
      </span>
    </div>
  )
}
