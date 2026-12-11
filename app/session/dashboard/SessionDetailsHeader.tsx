import type { ReactNode } from 'react'
import { LuArrowRightLeft, LuLock, LuLogOut } from 'react-icons/lu'

import { CopyButton } from '@s4wave/web/ui/CopyButton.js'
import {
  DashboardButton,
  type DashboardButtonProps,
} from '@s4wave/web/ui/DashboardButton.js'
import { MiddleEllipsis } from '@s4wave/web/ui/MiddleEllipsis.js'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@s4wave/web/ui/tooltip.js'

interface HeaderActionProps extends DashboardButtonProps {
  tooltip: string
  // collapseLabel hides the children below the inspector's 5xl container
  // width, leaving the lens tabs and title room. The tooltip names the
  // action at every width, since it renders in a portal outside the
  // container its label measures.
  collapseLabel?: boolean
}

// HeaderAction renders a dashboard button with its tooltip.
function HeaderAction({
  tooltip,
  collapseLabel,
  children,
  ...props
}: HeaderActionProps) {
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <DashboardButton {...props}>
          {collapseLabel ? (
            <span className="hidden @5xl:inline">{children}</span>
          ) : (
            children
          )}
        </DashboardButton>
      </TooltipTrigger>
      <TooltipContent side="bottom">{tooltip}</TooltipContent>
    </Tooltip>
  )
}

// SessionDetailsHeaderActionsProps are the props of SessionDetailsHeaderActions.
export interface SessionDetailsHeaderActionsProps {
  lockDisabled: boolean
  showLogout: boolean
  loggingOut: boolean
  onChangeAccount: () => void
  onLock: () => void
  onLogout: () => void
}

// SessionDetailsHeaderActions renders the account-level actions of the
// Account overlay's top bar: Change Account, Lock and, for a cloud session,
// Logout.
export function SessionDetailsHeaderActions({
  lockDisabled,
  showLogout,
  loggingOut,
  onChangeAccount,
  onLock,
  onLogout,
}: SessionDetailsHeaderActionsProps) {
  return (
    <>
      <HeaderAction
        icon={<LuArrowRightLeft aria-hidden className="size-4" />}
        onClick={onChangeAccount}
        aria-label="Change Account"
        tooltip="Change Account"
        collapseLabel
      >
        Change Account
      </HeaderAction>
      <HeaderAction
        icon={<LuLock aria-hidden className="size-4" />}
        onClick={onLock}
        aria-label="Lock"
        disabled={lockDisabled}
        tooltip="Lock"
        collapseLabel
      >
        Lock
      </HeaderAction>
      {showLogout && (
        <HeaderAction
          icon={<LuLogOut aria-hidden className="size-4" />}
          variant="destructive"
          onClick={onLogout}
          aria-label={loggingOut ? 'Logging out' : 'Logout'}
          disabled={loggingOut}
          tooltip="Logout (revoke cloud session)"
          collapseLabel={false}
        >
          <span className="hidden @5xl:inline">
            {loggingOut ? 'Logging out…' : 'Logout'}
          </span>
        </HeaderAction>
      )}
    </>
  )
}

// PeerIdBadge shows the peer id, shortened in its middle, with a copy button
// on header hover, and always on a touch screen, which has no hover.
export function PeerIdBadge({ peerId }: { peerId: string }): ReactNode {
  return (
    <span className="border-foreground/8 bg-background-card/40 text-foreground-alt/45 ml-1 hidden max-w-36 min-w-0 items-center gap-1 rounded border px-1.5 py-0.5 font-mono text-xs font-normal opacity-0 transition-opacity group-focus-within/header:opacity-100 group-hover/header:opacity-100 @4xl:flex [@media(pointer:coarse)]:opacity-100">
      <MiddleEllipsis value={peerId} />
      <CopyButton
        text={peerId}
        label="Copy session ID"
        variant="toolbar"
        className="size-5 [@media(pointer:coarse)]:size-11"
      />
    </span>
  )
}
