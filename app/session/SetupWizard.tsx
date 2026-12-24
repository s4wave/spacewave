import { useEffect, useRef } from 'react'

import { useNavigate, useParams } from '@s4wave/web/router/router-context.js'
import { useSetupWizard } from '@s4wave/app/session/setup/useSetupWizard.js'
import { CloudSetupWizard } from '@s4wave/app/provider/spacewave/CloudSetupWizard.js'
import { WarningCard } from '@s4wave/app/session/setup/LocalSessionSetup.js'
import { SetupSteps } from '@s4wave/app/session/setup/SetupSteps.js'
import { useDownloadDesktopApp } from '@s4wave/app/download/handler.js'
import { type LocalSessionOnboardingContextValue } from '@s4wave/app/session/setup/LocalSessionOnboardingContext.js'
import {
  useOptionalLocalSessionOnboardingContext,
  useSessionOnboardingState,
} from '@s4wave/app/session/setup/local-session-onboarding-context.js'
import { completeAndDismissLocalSessionOnboardingProviderChoice } from '@s4wave/app/session/setup/local-session-onboarding-state.js'

import type { SetupWizardState } from '@s4wave/app/session/setup/useSetupWizard.js'

// SetupWizard dispatches to the cloud or local variant based on
// the session's provider ID.
export function SetupWizard() {
  const localOnboarding = useOptionalLocalSessionOnboardingContext()
  if (localOnboarding) {
    return <SetupWizardWithOnboarding onboarding={localOnboarding} />
  }

  return <SetupWizardWithOwnedOnboarding />
}

function SetupWizardWithOwnedOnboarding() {
  const onboarding = useSessionOnboardingState()
  return <SetupWizardWithOnboarding onboarding={onboarding} />
}

function SetupWizardWithOnboarding({
  onboarding,
}: {
  onboarding: LocalSessionOnboardingContextValue
}) {
  const navigate = useNavigate()
  const params = useParams()
  const isReturning = params['*'] === 'returning'
  const exitPath = isReturning ? '../../' : '../'

  const wiz = useSetupWizard(onboarding)

  if (wiz.providerId === 'spacewave' && !isReturning) {
    return (
      <CloudSetupWizard wiz={wiz} exitPath={exitPath} navigate={navigate} />
    )
  }
  return (
    <LocalSetupWizard
      wiz={wiz}
      onboarding={onboarding}
      exitPath={exitPath}
      navigate={navigate}
    />
  )
}

// useCompleteProviderChoice marks the provider choice complete once the
// onboarding state loads. The user already chose local to reach the wizard.
function useCompleteProviderChoice(
  onboarding: LocalSessionOnboardingContextValue,
) {
  const requestedProviderChoiceRef = useRef(false)
  const {
    loading: onboardingLoading,
    providerChoiceComplete,
    setOnboarding,
  } = onboarding

  useEffect(() => {
    if (onboardingLoading) return
    if (providerChoiceComplete) return
    if (requestedProviderChoiceRef.current) return
    requestedProviderChoiceRef.current = true
    setOnboarding(completeAndDismissLocalSessionOnboardingProviderChoice)
  }, [onboardingLoading, providerChoiceComplete, setOnboarding])
}

// LocalSetupWizard is the setup page of a local session. Its summary card warns
// that the data lives only on this device.
function LocalSetupWizard({
  wiz,
  onboarding,
  exitPath,
  navigate,
}: {
  wiz: SetupWizardState
  onboarding: LocalSessionOnboardingContextValue
  exitPath: string
  navigate: (to: { path: string }) => void
}) {
  const downloadDesktopApp = useDownloadDesktopApp()
  useCompleteProviderChoice(onboarding)

  return (
    <SetupSteps
      wiz={wiz}
      title="Your data lives on this device"
      detail="Free local storage is ready to use. A few optional steps to secure your account."
      provesIdentity={false}
      onContinue={() => navigate({ path: exitPath })}
    >
      <WarningCard
        onDownload={downloadDesktopApp}
        onUpgrade={() => navigate({ path: `${exitPath}plan` })}
      />
    </SetupSteps>
  )
}
