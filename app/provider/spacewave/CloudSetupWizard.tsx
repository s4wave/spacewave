import { LuCheck, LuCloud } from 'react-icons/lu'

import { SetupSteps } from '@s4wave/app/session/setup/SetupSteps.js'
import type { SetupWizardState } from '@s4wave/app/session/setup/useSetupWizard.js'

const CLOUD_PERKS = [
  'Cloud sync and backup active',
  'Shared Spaces with collaborators',
  'Always-on sync across all devices',
  'End-to-end encrypted',
]

/** CloudPerksCard confirms the active subscription and lists what it enables. */
function CloudPerksCard() {
  return (
    <div className="border-brand/30 bg-background-card/50 overflow-hidden rounded-lg border p-6">
      <div className="mb-4 flex items-center gap-3">
        <div className="bg-brand/10 flex size-10 items-center justify-center rounded-lg">
          <LuCloud className="text-brand size-5" />
        </div>
        <div>
          <h2 className="text-foreground font-semibold">You are all set!</h2>
          <p className="text-foreground-alt text-xs">
            Your cloud subscription is now active.
          </p>
        </div>
      </div>
      <div className="grid grid-cols-2 gap-3">
        {CLOUD_PERKS.map((text) => (
          <div key={text} className="flex items-start gap-2">
            <LuCheck className="text-brand mt-0.5 size-3.5 shrink-0" />
            <span className="text-foreground-alt text-xs">{text}</span>
          </div>
        ))}
      </div>
    </div>
  )
}

// CloudSetupWizard renders the post-checkout welcome page for cloud sessions.
export function CloudSetupWizard({
  wiz,
  exitPath,
  navigate,
}: {
  wiz: SetupWizardState
  exitPath: string
  navigate: (to: { path: string }) => void
}) {
  return (
    <SetupSteps
      wiz={wiz}
      title="Welcome to Spacewave Cloud!"
      detail="Your subscription is active. A few optional steps to secure your account."
      provesIdentity
      onContinue={() => navigate({ path: exitPath })}
    >
      <CloudPerksCard />
    </SetupSteps>
  )
}
