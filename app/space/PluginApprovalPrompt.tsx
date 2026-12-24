import { PluginApprovalState } from '@s4wave/sdk/plugin/approval/approval.pb.js'
import { Button } from '@s4wave/web/ui/button.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'

import type { PendingApproval } from './plugin-approval.js'

interface PluginApprovalPromptProps {
  pluginId: string
  approval: PendingApproval
  // deciding shows that this plugin's decision is being saved.
  deciding: boolean
  // disabled locks the prompt while any plugin of the list changes.
  disabled: boolean
  onDecide: (state: PluginApprovalState) => void
}

/**
 * PluginApprovalPrompt asks this device's person whether a plugin build may
 * run, and says what it can reach. A refused build can still be allowed.
 */
export function PluginApprovalPrompt({
  pluginId,
  approval,
  deciding,
  disabled,
  onDecide,
}: PluginApprovalPromptProps) {
  return (
    <div
      role="group"
      aria-label={`Approve ${pluginId}`}
      className="mt-2 flex flex-wrap items-center justify-between gap-x-3 gap-y-2"
    >
      <p className="text-foreground-alt min-w-40 flex-1 text-xs leading-relaxed">
        Revision {approval.rev.toString()} would run with your full access to
        Spacewave. Allow it only if you trust it.
      </p>
      <div className="ml-auto flex shrink-0 items-center gap-1.5">
        {!approval.refused && (
          <Button
            variant="ghost"
            size="sm"
            disabled={disabled}
            aria-label={`Decline ${pluginId}`}
            onClick={() =>
              onDecide(PluginApprovalState.PluginApprovalState_DECLINED)
            }
          >
            Decline
          </Button>
        )}
        <Button
          variant="brandOutline"
          size="sm"
          disabled={disabled}
          aria-label={`Allow ${pluginId}`}
          onClick={() =>
            onDecide(PluginApprovalState.PluginApprovalState_ALLOWED)
          }
        >
          {deciding ? <Spinner size="sm" /> : 'Allow'}
        </Button>
      </div>
    </div>
  )
}
