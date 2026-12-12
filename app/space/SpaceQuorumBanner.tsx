import { LuShieldAlert } from 'react-icons/lu'

import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'

// SpaceQuorumBanner shows a non-blocking status bar in the Space shell when
// group quorum is degraded. Local edits stay unblocked and the button links
// directly to Space Settings -> Recovery.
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
      className="text-foreground flex flex-wrap items-center justify-between gap-2 border-b border-amber-500/30 bg-amber-500/10 px-3 py-1.5 text-xs"
    >
      <div className="flex min-w-0 items-center gap-2">
        <LuShieldAlert className="size-3.5 shrink-0 text-amber-500" />
        <span>
          <strong>Quorum degraded</strong> ({reachable} of {needed} votes
          reachable). Local edits continue normally; device removal and
          checkpoints await recovery.
        </span>
      </div>
      {onOpenRecovery && (
        <button
          type="button"
          onClick={onOpenRecovery}
          className="shrink-0 rounded border border-amber-500/40 bg-amber-500/15 px-2 py-0.5 text-xs font-medium transition-colors hover:bg-amber-500/25"
        >
          Space Settings → Recovery
        </button>
      )}
    </div>
  )
}
