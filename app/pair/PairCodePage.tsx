/* eslint-disable react-doctor/rerender-state-only-in-handlers */
import { useCallback, useEffect, useRef, useState } from 'react'
import { LuLink } from 'react-icons/lu'

import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { useNavigate, useParams } from '@s4wave/web/router/router-context.js'
import { useRootResource } from '@s4wave/web/hooks/useRootResource.js'
import type { RegisterCleanup } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { preparePairingSession } from './prepare-session.js'
import { forgetPairingPeer, resolvedPairingPeer } from './pairing-peer.js'
import {
  PAIR_ACCEPT_FAILED,
  PAIR_CONNECT_FAILED,
  PAIR_CONNECTION_LOST,
  pairFailure,
  type PairFailure,
} from './pair-copy.js'
import { PairingVerificationStep } from '@s4wave/app/session/setup/PairingVerificationStep.js'
import { LinkDeviceDoneStep } from '@s4wave/app/session/setup/LinkDeviceDoneStep.js'
import type { SessionListEntry } from '@s4wave/core/session/session.pb.js'
import {
  PAIRING_CODE_NOT_FOUND,
  pairingErrorMessage,
} from '@s4wave/app/session/setup/pairing-copy.js'
import { usePairingWatch } from '@s4wave/app/session/setup/usePairingWatch.js'
import type { Root } from '@s4wave/sdk/root'
import type { Session } from '@s4wave/sdk/session/session.js'
import { DirectAnswerFields } from '@s4wave/app/session/setup/DirectAnswerFields.js'
import { LinkDeviceBackButton } from '@s4wave/app/session/setup/LinkDeviceBackButton.js'
import { PairingCodeInput } from '@s4wave/app/session/setup/PairingCodeInput.js'
import {
  cleanPairingCode,
  extractDirectOffer,
} from '@s4wave/app/session/setup/pairing-code.js'
import { QRScannerModal } from '@s4wave/app/session/setup/QRScannerModal.js'
import {
  SetupStep,
  SetupStepActions,
  SetupStepButton,
  SetupStepCard,
  SetupStepHeader,
} from '@s4wave/app/session/setup/SetupStep.js'

type PairStep = 'enter' | 'direct' | 'verify' | 'done'
type DisposableResource = { [Symbol.dispose](): void }

export interface PairCodePageProps {
  // session is used instead of creating one on submit when provided.
  session?: Session | null
  // backPath specifies where the back button navigates. Defaults to '/'.
  backPath?: string
  // donePath specifies where to navigate after pairing completes.
  // Defaults to '/u/{idx}'.
  donePath?: string
}

function usePairRouteCleanup(): RegisterCleanup {
  const resourcesRef = useRef<DisposableResource[]>([])
  const releasedRef = useRef(false)

  useEffect(() => {
    releasedRef.current = false
    return () => {
      releasedRef.current = true
      for (let i = resourcesRef.current.length - 1; i >= 0; i--) {
        resourcesRef.current[i][Symbol.dispose]()
      }
      resourcesRef.current = []
    }
  }, [])

  return useCallback((resource) => {
    if (!resource) return resource
    if (releasedRef.current) {
      resource[Symbol.dispose]()
      return resource
    }
    resourcesRef.current.push(resource)
    return resource
  }, [])
}

// PairErrorNotice states a pairing failure as an alert ViewerNotice that
// wraps inside the narrow pairing card.
function PairErrorNotice({ failure }: { failure: PairFailure }) {
  return (
    <div className="overflow-hidden rounded-md">
      <ViewerNotice testId="pair-error" role="alert" tone="alert">
        <span className="font-medium">{failure.lead}</span>
        {failure.detail ? (
          <>
            {' '}
            <span className="text-foreground-alt">{failure.detail}</span>
          </>
        ) : null}
      </ViewerNotice>
    </div>
  )
}

interface PairCodeEnterStepProps {
  code: string
  loading: boolean
  error: string | null
  canSubmit: boolean
  onCodeChange: (code: string) => void
  onSubmit: () => void
  onBack: () => void
  onDirect: () => void
}

/** PairCodeEnterStep collects the 8-character pairing code shown on the other device. */
function PairCodeEnterStep({
  code,
  loading,
  error,
  canSubmit,
  onCodeChange,
  onSubmit,
  onBack,
  onDirect,
}: PairCodeEnterStepProps) {
  const ready = !loading && code.length === 8 && canSubmit

  return (
    <SetupStep>
      <SetupStepHeader icon={<LuLink />} title="Pair another device">
        <p>Enter the code shown on your other device.</p>
      </SetupStepHeader>

      <div className="space-y-3">
        <PairingCodeInput
          value={code}
          onChange={onCodeChange}
          onSubmit={() => ready && onSubmit()}
          disabled={loading}
        />
        <div className="flex justify-center">
          <SetupStepButton
            rank="quiet"
            label="Use a QR code or link"
            className="flex-none"
            disabled={loading}
            onClick={onDirect}
          />
        </div>
      </div>

      {error && <PairErrorNotice failure={{ lead: error }} />}

      <SetupStepActions>
        <LinkDeviceBackButton onClick={onBack} />
        <SetupStepButton
          rank="primary"
          icon={<LuLink aria-hidden />}
          label="Connect"
          busy={loading}
          disabled={!ready}
          onClick={onSubmit}
        />
      </SetupStepActions>
    </SetupStep>
  )
}

// PairCodePage handles device pairing code entry and verification.
// Two modes: top-level (#/pair/:code) creates a session on submit,
// session-scoped (#/u/N/pair) uses the already-mounted session.
export function PairCodePage(props: PairCodePageProps) {
  const providedSession = props.session ?? null
  const params = useParams()
  const rawCode = params.code ?? ''
  const isDirectMode = rawCode === 'direct' || rawCode.length > 8
  const initialCode = isDirectMode ? '' : cleanPairingCode(rawCode)
  const initialOfferPayload = rawCode.length > 8 ? rawCode : undefined
  const navigate = useNavigate()

  const rootResource = useRootResource()
  const root = useResourceValue(rootResource)
  const registerCleanup = usePairRouteCleanup()

  const [step, setStep] = useState<PairStep>(isDirectMode ? 'direct' : 'enter')
  const [code, setCode] = useState(initialCode)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  // refusedCode is the code the relay reported unknown or expired; Connect
  // stays off until the person enters another.
  const [refusedCode, setRefusedCode] = useState<string | null>(null)
  const [remotePeerId, setRemotePeerId] = useState<string | null>(null)
  const [currentSession, setCurrentSession] = useState<Session | null>(
    providedSession,
  )
  const sessionRef = useRef<Session | null>(providedSession)

  // Keep sessionRef in sync when the session prop changes.
  useEffect(() => {
    if (!providedSession) return
    sessionRef.current = providedSession
    const timer = window.setTimeout(() => setCurrentSession(providedSession), 0)
    return () => window.clearTimeout(timer)
  }, [providedSession])

  const handleSubmit = useCallback(async () => {
    if (code.length < 8) return
    setLoading(true)
    setError(null)
    try {
      let session = sessionRef.current
      const controller = new AbortController()
      registerCleanup({ [Symbol.dispose]: () => controller.abort() })
      if (!session) {
        // Create a session when none is provided (top-level route).
        if (!root) return
        session = await preparePairingSession(
          root,
          controller.signal,
          registerCleanup,
        )
        sessionRef.current = session
        setCurrentSession(session)
      }
      const peerId = await session.completePairing(
        {
          code,
          offerCurrentAccount: providedSession != null,
          remotePeerId: resolvedPairingPeer(code),
        },
        controller.signal,
      )
      if (peerId) {
        setRemotePeerId(peerId)
        setStep('verify')
      }
    } catch (err) {
      const message =
        err instanceof Error ? err.message : 'Failed to complete pairing'
      const shown = pairingErrorMessage(message)
      setError(shown)
      if (shown === PAIRING_CODE_NOT_FOUND) setRefusedCode(code)
    } finally {
      setLoading(false)
    }
  }, [root, code, registerCleanup, providedSession])

  const handleBack = useCallback(() => {
    navigate({ path: props.backPath ?? '/' })
  }, [navigate, props.backPath])

  // The relay consumed the code on the first attempt, so a new attempt
  // starts from an empty code and forgets the peer the code resolved to.
  const restartPairing = useCallback(() => {
    forgetPairingPeer(code)
    setCode('')
    setError(null)
    setRemotePeerId(null)
    setStep(isDirectMode ? 'direct' : 'enter')
  }, [code, isDirectMode])

  const handleSessionCreated = useCallback((sess: Session) => {
    sessionRef.current = sess
    setCurrentSession(sess)
  }, [])

  const handleRemotePeerResolved = useCallback((peerId: string) => {
    setRemotePeerId(peerId)
    setStep('verify')
  }, [])

  const handleLinkMore = useCallback(
    (entry?: SessionListEntry) => {
      if (entry?.sessionIndex != null) {
        navigate({ path: `/u/${entry.sessionIndex}/setup/link-device` })
        return
      }
      restartPairing()
    },
    [navigate, restartPairing],
  )

  const handleDone = useCallback(
    (entry?: SessionListEntry) => {
      navigate({
        path:
          entry?.sessionIndex != null
            ? `/u/${entry.sessionIndex}`
            : (props.donePath ?? '/'),
      })
    },
    [navigate, props.donePath],
  )

  return (
    <div className="flex h-full min-h-0 w-full min-w-0 flex-1 flex-col items-center overflow-y-auto p-4">
      <div className="my-auto w-full max-w-md min-w-0">
        <SetupStepCard>
          {step === 'enter' && (
            <PairCodeEnterStep
              code={code}
              loading={loading}
              error={error}
              canSubmit={(!!providedSession || !!root) && code !== refusedCode}
              onCodeChange={setCode}
              onSubmit={() => void handleSubmit()}
              onBack={handleBack}
              onDirect={() => setStep('direct')}
            />
          )}

          {step === 'direct' && (
            <PairDirectStep
              initialOfferPayload={initialOfferPayload}
              session={currentSession}
              offerCurrentAccount={providedSession != null}
              root={root ?? null}
              registerCleanup={registerCleanup}
              onSessionCreated={handleSessionCreated}
              onRemotePeerResolved={handleRemotePeerResolved}
              onBack={handleBack}
            />
          )}

          {step === 'verify' && (
            <PairingVerificationStep
              session={currentSession}
              onContinue={() => setStep('done')}
              onAbort={restartPairing}
            />
          )}

          {step === 'done' && (
            <LinkDeviceDoneStep
              session={currentSession}
              remotePeerId={remotePeerId}
              onDone={handleDone}
              onLinkMore={handleLinkMore}
            />
          )}
        </SetupStepCard>
      </div>
    </div>
  )
}

// Direct pairing (no-cloud WebRTC answerer).

interface PairDirectStepProps {
  initialOfferPayload?: string
  session: Session | null
  offerCurrentAccount: boolean
  root: Root | null
  registerCleanup: RegisterCleanup
  onSessionCreated: (session: Session) => void
  onRemotePeerResolved: (peerId: string) => void
  onBack: () => void
}

// PairDirectStep handles the no-cloud answerer flow: accepts an offer (via
// paste or QR scan), auto-creates a local session if needed, calls
// acceptLocalPairingOffer, and displays the answer payload for the offerer.
function PairDirectStep({
  initialOfferPayload,
  session,
  offerCurrentAccount,
  root,
  registerCleanup,
  onSessionCreated,
  onRemotePeerResolved,
  onBack,
}: PairDirectStepProps) {
  const [offerInput, setOfferInput] = useState(initialOfferPayload ?? '')
  const [answerPayload, setAnswerPayload] = useState<string | null>(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<PairFailure | null>(null)
  const [scanning, setScanning] = useState(false)
  const sessionRef = useRef<Session | null>(session)

  useEffect(() => {
    if (!session) return
    sessionRef.current = session
  }, [session])

  const ensureSession = useCallback(async (): Promise<Session | null> => {
    if (sessionRef.current) return sessionRef.current
    if (!root) return null
    const controller = new AbortController()
    registerCleanup({ [Symbol.dispose]: () => controller.abort() })
    const session = await preparePairingSession(
      root,
      controller.signal,
      registerCleanup,
    )
    sessionRef.current = session
    onSessionCreated(session)
    return session
  }, [root, registerCleanup, onSessionCreated])

  const handleAcceptOffer = useCallback(
    async (payload: string) => {
      if (!payload.trim()) return
      setLoading(true)
      setError(null)
      try {
        const sess = await ensureSession()
        if (!sess) return
        const controller = new AbortController()
        registerCleanup({ [Symbol.dispose]: () => controller.abort() })
        const resp = await sess.acceptLocalPairingOffer(
          extractDirectOffer(payload.trim()),
          offerCurrentAccount,
          controller.signal,
        )
        setAnswerPayload(resp.answerPayload ?? null)
      } catch (err) {
        setError(pairFailure(PAIR_ACCEPT_FAILED, err))
      } finally {
        setLoading(false)
      }
    },
    [ensureSession, registerCleanup, offerCurrentAccount],
  )

  // Auto-accept if the initial offer payload was provided via URL.
  const autoAccepted = useRef(false)
  useEffect(() => {
    if (initialOfferPayload && !autoAccepted.current) {
      autoAccepted.current = true
      void handleAcceptOffer(initialOfferPayload)
    }
  }, [initialOfferPayload, handleAcceptOffer])

  const handleSubmit = useCallback(() => {
    void handleAcceptOffer(offerInput)
  }, [handleAcceptOffer, offerInput])

  const handleQRScanned = useCallback(
    (decoded: string) => {
      setScanning(false)
      const payload = extractDirectOffer(decoded)
      setOfferInput(payload)
      void handleAcceptOffer(payload)
      return true
    },
    [handleAcceptOffer],
  )

  // A failed direct link ends this offer: the other device needs a new one.
  const handleLinkFailure = useCallback((message: string) => {
    setAnswerPayload(null)
    setOfferInput('')
    setError(pairFailure(PAIR_CONNECT_FAILED, message))
  }, [])

  // Watch pairing status for the peer or a failure after the answer is shared.
  usePairingWatch({
    session: session ?? sessionRef.current,
    enabled: !!answerPayload,
    reportFailures: true,
    streamFailure: PAIR_CONNECTION_LOST,
    onPeerResolved: onRemotePeerResolved,
    onFailure: handleLinkFailure,
  })

  return (
    <SetupStep>
      {scanning && (
        <QRScannerModal
          title="Scan QR code"
          hint="Point your camera at the QR code on your other device."
          containerId="pair-direct-qr-scanner"
          qrboxSize={250}
          onDecoded={handleQRScanned}
          onClose={() => setScanning(false)}
        />
      )}

      <DirectAnswerFields
        offerInput={offerInput}
        onOfferInput={setOfferInput}
        answerPayload={answerPayload}
        onScan={() => setScanning(true)}
      />

      {error && <PairErrorNotice failure={error} />}

      <SetupStepActions>
        <LinkDeviceBackButton onClick={onBack} />
        {!answerPayload && (
          <SetupStepButton
            rank="primary"
            icon={<LuLink aria-hidden />}
            label="Accept offer"
            busy={loading}
            disabled={loading || !offerInput.trim() || (!session && !root)}
            onClick={handleSubmit}
          />
        )}
      </SetupStepActions>
    </SetupStep>
  )
}
