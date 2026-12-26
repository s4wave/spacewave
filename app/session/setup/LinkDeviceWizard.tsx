import { useCallback, useState } from 'react'
import { LuExternalLink, LuMonitor } from 'react-icons/lu'

import { DirectAnswerStep } from './DirectAnswerStep.js'
import { DirectOfferStep } from './DirectOfferStep.js'
import { EnterCodeStep } from './EnterCodeStep.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'
import { LinkDeviceBackButton } from './LinkDeviceBackButton.js'
import { LinkDeviceChooseStep } from './LinkDeviceChooseStep.js'
import { LinkDeviceDoneStep } from './LinkDeviceDoneStep.js'
import { PairingStep } from './PairingStep.js'
import { PairingVerificationStep } from './PairingVerificationStep.js'
import { PairNearbyStep } from './PairNearbyStep.js'
import type { SessionListEntry } from '@s4wave/core/session/session.pb.js'
import type { NearbyTransportCapability } from '@s4wave/sdk/session/session.pb.js'
import { ExternalLink } from '@s4wave/app/landing/ExternalLink.js'
import { SetupPageLayout } from './SetupPageLayout.js'
import {
  SetupStep,
  SetupStepActions,
  SetupStepButton,
  SetupStepCard,
  SetupStepHeader,
} from './SetupStep.js'
import {
  useNavigate,
  useParentPaths,
  usePath,
} from '@s4wave/web/router/router-context.js'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { useSessionInfo } from '@s4wave/web/hooks/useSessionInfo.js'
import { useOptionalLocalSessionOnboardingContext } from '@s4wave/app/session/setup/local-session-onboarding-context.js'
import { SPACEWAVE_PUBLIC_BASE_URL } from '@s4wave/app/urls.js'
import type { Session } from '@s4wave/sdk/session/session.js'

type LinkStep =
  | 'choose'
  | 'download'
  | 'pairing'
  | 'enter_code'
  | 'nearby'
  | 'direct_offer'
  | 'direct_answer'
  | 'verify'
  | 'done'

export interface LinkDeviceWizardProps {
  exitPath?: string
}

// UnsupportedLink says why the choices do not show; busy while the session's
// capabilities load.
interface UnsupportedLink {
  title: string
  reason?: string
  busy?: boolean
}

// describeUnsupportedLink returns why device linking cannot start, or null
// when the session supports pairing.
function describeUnsupportedLink(
  error: Error | null | undefined,
  loading: boolean,
  pairingSupported: boolean,
): UnsupportedLink | null {
  if (error) {
    return { title: 'Device linking unavailable', reason: error.message }
  }
  if (loading) return { title: 'Checking this device…', busy: true }
  if (!pairingSupported) {
    return {
      title: 'Device linking unavailable',
      reason: 'This account’s provider can’t link devices.',
    }
  }
  return null
}

// LinkDeviceWizard renders the device linking wizard at /setup/link-device.
// Back navigation is owned per step: sub-steps return to the choose step via
// their in-card back control, and the choose step exits via Skip. The wizard
// deliberately renders no outer back chrome so no step shows two Back controls.
export function LinkDeviceWizard({ exitPath }: LinkDeviceWizardProps) {
  const [step, setStep] = useState<LinkStep>('choose')
  const [remotePeerId, setRemotePeerId] = useState<string | null>(null)

  const sessionResource = SessionContext.useContext()
  const session = useResourceValue(sessionResource)
  const {
    error: sessionInfoError,
    loading: sessionInfoLoading,
    providerId,
    sessionInfo,
  } = useSessionInfo(session)
  // The host's Wi-Fi Aware capability: undefined until session info loads,
  // null when the host reports none.
  const nearbyTransport = sessionInfo
    ? (sessionInfo.nearbyTransport ?? null)
    : undefined
  const navigate = useNavigate()
  const parentPaths = useParentPaths()
  const path = usePath()
  const fallbackExitPath = parentPaths[parentPaths.length - 1] ?? path
  const resolvedExitPath = exitPath ?? fallbackExitPath
  const onboarding = useOptionalLocalSessionOnboardingContext()

  const handleExit = useCallback(() => {
    navigate({ path: resolvedExitPath })
  }, [navigate, resolvedExitPath])

  const handleRemotePeerResolved = useCallback((peerId: string) => {
    setRemotePeerId(peerId)
    setStep('verify')
  }, [])

  const handleNearbyPaired = useCallback((peerId: string) => {
    setRemotePeerId(peerId || null)
    setStep('done')
  }, [])

  const handleDone = useCallback(
    (entry?: SessionListEntry) => {
      if (entry?.sessionIndex != null) {
        navigate({ path: `/u/${entry.sessionIndex}` })
        return
      }
      onboarding?.markProviderChoiceComplete()
      navigate({ path: resolvedExitPath })
    },
    [navigate, onboarding, resolvedExitPath],
  )

  const handleLinkMore = useCallback(
    (entry?: SessionListEntry) => {
      if (entry?.sessionIndex != null) {
        navigate({ path: `/u/${entry.sessionIndex}/setup/link-device` })
        return
      }
      setRemotePeerId(null)
      setStep('choose')
    },
    [navigate],
  )

  const pairingSupported = providerId === 'local' || providerId === 'spacewave'
  const unsupported = describeUnsupportedLink(
    sessionInfoError,
    sessionInfoLoading,
    pairingSupported,
  )

  return (
    <SetupPageLayout
      title="Link a device"
      subtitle="Open your Spaces on another device."
      showHeader={!unsupported && step === 'choose'}
    >
      {unsupported ? (
        <SetupStepCard>
          <UnsupportedLinkStep unsupported={unsupported} onDone={handleExit} />
        </SetupStepCard>
      ) : (
        <LinkStepView
          step={step}
          session={session}
          remotePeerId={remotePeerId}
          nearbyTransport={nearbyTransport}
          onStep={setStep}
          onSkip={handleExit}
          onRemotePeerResolved={handleRemotePeerResolved}
          onNearbyPaired={handleNearbyPaired}
          onDone={handleDone}
          onLinkMore={handleLinkMore}
        />
      )}
    </SetupPageLayout>
  )
}

interface LinkStepViewProps {
  step: LinkStep
  session: Session | null | undefined
  remotePeerId: string | null
  nearbyTransport: NearbyTransportCapability | null | undefined
  onStep: (step: LinkStep) => void
  onSkip: () => void
  onRemotePeerResolved: (peerId: string) => void
  onNearbyPaired: (peerId: string) => void
  onDone: (entry?: SessionListEntry) => void
  onLinkMore: (entry?: SessionListEntry) => void
}

// LinkStepView renders the choices on the page, and each step in a card.
function LinkStepView({
  step,
  session,
  remotePeerId,
  nearbyTransport,
  onStep,
  onSkip,
  onRemotePeerResolved,
  onNearbyPaired,
  onDone,
  onLinkMore,
}: LinkStepViewProps) {
  if (step === 'choose') {
    return (
      <LinkDeviceChooseStep
        nearbyTransport={nearbyTransport}
        onDownload={() => onStep('download')}
        onGenerate={() => onStep('pairing')}
        onPairNearby={() => onStep('nearby')}
        onEnterCode={() => onStep('enter_code')}
        onDirectOffer={() => onStep('direct_offer')}
        onDirectAnswer={() => onStep('direct_answer')}
        onSkip={onSkip}
      />
    )
  }

  return (
    <SetupStepCard>
      <LinkStepBody
        step={step}
        session={session}
        remotePeerId={remotePeerId}
        nearbyTransport={nearbyTransport}
        onStep={onStep}
        onRemotePeerResolved={onRemotePeerResolved}
        onNearbyPaired={onNearbyPaired}
        onDone={onDone}
        onLinkMore={onLinkMore}
      />
    </SetupStepCard>
  )
}

interface LinkStepBodyProps extends Omit<LinkStepViewProps, 'step' | 'onSkip'> {
  step: Exclude<LinkStep, 'choose'>
}

// LinkStepBody renders the step a person chose, with Back to the choices.
function LinkStepBody({
  step,
  session,
  remotePeerId,
  nearbyTransport,
  onStep,
  onRemotePeerResolved,
  onNearbyPaired,
  onDone,
  onLinkMore,
}: LinkStepBodyProps) {
  const backToChoose = () => onStep('choose')

  switch (step) {
    case 'download':
      return (
        <DownloadStep
          onContinue={() => onStep('pairing')}
          onBack={backToChoose}
        />
      )
    case 'pairing':
      return (
        <PairingStep
          session={session}
          onRemotePeerResolved={onRemotePeerResolved}
          onBack={backToChoose}
        />
      )
    case 'enter_code':
      return (
        <EnterCodeStep
          session={session}
          onRemotePeerResolved={onRemotePeerResolved}
          onBack={backToChoose}
        />
      )
    case 'nearby':
      return (
        <PairNearbyStep
          session={session}
          capability={nearbyTransport}
          onPaired={onNearbyPaired}
          onBack={backToChoose}
        />
      )
    case 'direct_offer':
      return (
        <DirectOfferStep
          session={session}
          onRemotePeerResolved={onRemotePeerResolved}
          onBack={backToChoose}
        />
      )
    case 'direct_answer':
      return (
        <DirectAnswerStep
          session={session}
          onRemotePeerResolved={onRemotePeerResolved}
          onBack={backToChoose}
        />
      )
    case 'verify':
      return (
        <PairingVerificationStep
          session={session}
          onContinue={() => onStep('done')}
          onAbort={backToChoose}
        />
      )
    case 'done':
      return (
        <LinkDeviceDoneStep
          session={session}
          remotePeerId={remotePeerId}
          onDone={onDone}
          onLinkMore={onLinkMore}
        />
      )
  }
}

interface UnsupportedLinkStepProps {
  unsupported: UnsupportedLink
  onDone: () => void
}

function UnsupportedLinkStep({
  unsupported: { title, reason, busy },
  onDone,
}: UnsupportedLinkStepProps) {
  return (
    <SetupStep>
      <SetupStepHeader
        icon={busy ? <Spinner /> : <LuMonitor />}
        tone="neutral"
        title={title}
      >
        {reason && <p>{reason}</p>}
      </SetupStepHeader>
      <SetupStepActions>
        <SetupStepButton label="Back" onClick={onDone} />
      </SetupStepActions>
    </SetupStep>
  )
}

interface DownloadStepProps {
  onContinue: () => void
  onBack: () => void
}

function DownloadStep({ onContinue, onBack }: DownloadStepProps) {
  return (
    <SetupStep>
      <SetupStepHeader icon={<LuMonitor />} title="Download the desktop app">
        <p>Install it on your computer, then come back here to link it.</p>
      </SetupStepHeader>

      <ExternalLink
        href={`${SPACEWAVE_PUBLIC_BASE_URL}/#/download`}
        className="border-brand/40 bg-brand/20 text-foreground hover:border-brand/60 hover:bg-brand/30 focus-visible:outline-brand flex h-9 items-center justify-center gap-2 rounded-md border text-sm font-medium transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 pointer-coarse:h-11"
      >
        Choose a download
        <LuExternalLink aria-hidden className="size-4" />
      </ExternalLink>

      <SetupStepActions>
        <LinkDeviceBackButton onClick={onBack} />
        <SetupStepButton label="I have the desktop app" onClick={onContinue} />
      </SetupStepActions>
    </SetupStep>
  )
}
