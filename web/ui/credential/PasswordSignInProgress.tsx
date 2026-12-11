import { LuTimer } from 'react-icons/lu'

import { AuthProgressCard } from '@s4wave/web/ui/credential/AuthProgressCard.js'
import {
  signInStepIndex,
  signInStepLabels,
  type ActiveSignInProgress,
} from '@s4wave/web/ui/credential/sign-in-progress.js'
import {
  formatElapsed,
  useElapsedSeconds,
} from '@s4wave/web/ui/credential/useElapsedSeconds.js'

// slowKeyDerivationSeconds is how long key derivation runs before the card
// explains why it is still running.
export const slowKeyDerivationSeconds = 5

// slowKeyDerivationNote explains a long key derivation. The derivation is
// memory hard by design and runs on this device before any request is sent.
export const slowKeyDerivationNote =
  'Deriving your key locally can take a few minutes on a busy device. Spacewave is still working, so keep this page open.'

// PasswordSignInProgress renders the progress card of a running password
// attempt: the steps the attempt has passed, the running step with its live
// elapsed time, and, once key derivation runs long, a note that the work is
// still going. Its elapsed timer stops when the phase changes or the card
// unmounts.
export function PasswordSignInProgress({
  progress,
}: {
  progress: ActiveSignInProgress
}) {
  // Time the running phase and pick the steps the flow shows.
  const elapsed = useElapsedSeconds(progress.phaseStartedAt)
  const steps = signInStepLabels(progress.flow, progress.state)
  const activeStep = signInStepIndex(progress.state)
  const slow =
    progress.state === 'deriving_key' && elapsed >= slowKeyDerivationSeconds

  // Announce the running step, and the slow derivation note once it appears.
  const status = (
    <>
      <span>
        Step {activeStep + 1} of {steps.length}: {steps[activeStep]}
      </span>
      {slow && <span className="mt-1 block">{slowKeyDerivationNote}</span>}
    </>
  )

  return (
    <AuthProgressCard
      title={
        progress.flow === 'create'
          ? 'Creating your secure account'
          : 'Signing in securely'
      }
      detail="Your password never leaves this device. Spacewave derives your account key here, then registers this session."
      steps={steps}
      activeStep={activeStep}
      status={status}
    >
      <div
        role="timer"
        aria-label="Time on this step"
        className="text-foreground-alt/70 mt-2 flex items-center gap-1.5 font-mono text-xs tabular-nums"
      >
        <LuTimer className="size-3" aria-hidden="true" />
        <span>{formatElapsed(elapsed)}</span>
      </div>
    </AuthProgressCard>
  )
}
