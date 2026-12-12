import { LuShieldAlert } from 'react-icons/lu'

import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { Button } from '@s4wave/web/ui/button.js'

// SpaceQuorumBanner shows a non-blocking status bar in the Space shell when
// group quorum is degraded. Local edits stay unblocked and the button opens
// the Recovery section of the Space settings. It takes the warning tokens of
// the other shell banners (MissingBillingAccountBanner).
export function SpaceQuorumBanner() {
  const { quorumHealthState, onOpenRecovery } =
    SpaceContainerContext.useContext()

  if (!quorumHealthState?.degraded) {
    return null
  }

  const reachable = Number(quorumHealthState.reachableWeight ?? 0n)
  const needed = Number(quorumHealthState.quorumWeight ?? 0n)

  return (
    <div
      role="status"
      aria-live="polite"
      className="text-foreground border-warning/20 bg-warning/5 flex flex-wrap items-center justify-between gap-2 border-b px-3 py-1.5 text-xs"
    >
      <div className="flex min-w-0 items-center gap-2">
        <LuShieldAlert aria-hidden className="text-warning size-3.5 shrink-0" />
        <span>
          <strong>Quorum degraded</strong> ({reachable} of {needed} votes
          reachable). Local edits continue normally; device removal and
          checkpoints await recovery.
        </span>
      </div>
      {onOpenRecovery && (
        <Button
          variant="outline"
          size="xs"
          onClick={onOpenRecovery}
          className="ml-auto shrink-0"
        >
          Open recovery
        </Button>
      )}
    </div>
  )
}
