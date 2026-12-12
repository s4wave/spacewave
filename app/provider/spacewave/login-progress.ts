import { LoginAccountPhase } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import type { SignInProgressReporter } from '@s4wave/web/ui/login-form.js'

// reportLoginAccountPhase reports a phase of a running LoginAccount on the
// sign-in progress card. The card starts in its key derivation step, so
// DERIVING_KEY and an unknown phase report nothing.
export function reportLoginAccountPhase(
  report: SignInProgressReporter,
  phase: LoginAccountPhase,
): void {
  switch (phase) {
    case LoginAccountPhase.LoginAccountPhase_REGISTERING_SESSION:
      report('registering_session')
      return
    case LoginAccountPhase.LoginAccountPhase_LEGACY_RETRY:
      report('legacy_retry')
      return
    case LoginAccountPhase.LoginAccountPhase_LOADING_ACCOUNT:
      report('completing')
      return
  }
}
