import { LuShieldAlert } from 'react-icons/lu'

import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { Button } from '@s4wave/web/ui/button.js'

// SpaceQuorumBanner shows a non-blocking warning notice in the Space shell
// when too few voting members are reachable to approve changes. Editing
// stays unblocked. When somebody holds recovery shares, a press opens the
// Recovery section of the Space settings. The press wraps under the text in a
// narrow pane.
export function SpaceQuorumBanner() {
  const { quorumHealthState, onOpenRecovery } =
    SpaceContainerContext.useContext()

  if (!quorumHealthState?.degraded) {
    return null
  }

  const reachable = Number(quorumHealthState.reachableWeight ?? 0n)
  const needed = Number(quorumHealthState.quorumWeight ?? 0n)
  const recoverable = !!quorumHealthState.recoverySharesHandedOut

  return (
    <ViewerNotice
      testId="space-quorum-banner"
      role="status"
      tone="warning"
      icon={<LuShieldAlert />}
      actions={
        recoverable &&
        onOpenRecovery && (
          <Button variant="outline" size="xs" onClick={onOpenRecovery}>
            Open recovery
          </Button>
        )
      }
    >
      <strong className="font-medium">
        Changes can't be approved right now.
      </strong>{' '}
      {quorumApprovalText(reachable, needed)} You can keep editing. Adding or
      removing devices waits until enough members are back
      {recoverable && ' or you recover the Space'}.
    </ViewerNotice>
  )
}

// quorumApprovalText says how many of the votes a change needs are reachable.
function quorumApprovalText(reachable: number, needed: number): string {
  return `Only ${reachable} of the ${needed} votes a change needs ${reachable === 1 ? 'is' : 'are'} reachable.`
}
