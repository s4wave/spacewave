import type { ReactNode } from 'react'
import { LuCheck, LuX } from 'react-icons/lu'

import type { PrincipalAssignment } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { cn } from '@s4wave/web/style/utils.js'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@s4wave/web/ui/DropdownMenu.js'
import { DropdownTriggerButton } from '@s4wave/web/ui/DropdownTriggerButton.js'

import { DetachAssignmentDialog } from './DetachAssignmentDialog.js'
import type { BillingAssignments } from './useBillingAssignments.js'

// AssigneeBadges lists who a billing account pays for, each with a button that
// detaches it.
export function AssigneeBadges({
  assignees,
  assignments,
}: {
  assignees: PrincipalAssignment[]
  assignments: BillingAssignments
}) {
  return assignees.map((a) => {
    const ownerType = a.ownerType === 'account' ? 'account' : 'organization'
    const ownerId = a.ownerId ?? ''
    const isPersonal =
      ownerType === 'account' && ownerId === assignments.callerAccountId
    const label = isPersonal ? 'Personal' : a.displayName || ownerId
    return (
      <span
        key={`${ownerType}:${ownerId}`}
        className="border-foreground/10 bg-foreground/5 text-foreground-alt flex max-w-full min-w-0 items-center gap-1 rounded-full border px-2 py-0.5 text-xs"
      >
        <span className="min-w-0 truncate" title={label}>
          {label}
        </span>
        <button
          type="button"
          onClick={() =>
            assignments.requestDetach({ ownerType, ownerId, label })
          }
          aria-label={`Detach ${label}`}
          className="hover:text-destructive shrink-0 cursor-pointer transition-colors"
        >
          <LuX className="size-3" />
        </button>
      </span>
    )
  })
}

// AssignMenu assigns one billing account to an account or organization.
export function AssignMenu({
  billingAccountId,
  assignees,
  assignments,
  align,
  triggerStyle,
  icon,
}: {
  billingAccountId: string
  assignees: PrincipalAssignment[]
  assignments: BillingAssignments
  align: 'start' | 'end'
  triggerStyle?: 'outline' | 'ghost'
  icon?: ReactNode
}) {
  const { targets, assigningId, assign } = assignments
  const assigning = !!assigningId && assigningId === billingAccountId
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        asChild
        disabled={!!assigningId || targets.length === 0}
      >
        <DropdownTriggerButton triggerStyle={triggerStyle} icon={icon}>
          {assigning ? 'Assigning…' : 'Assign to…'}
        </DropdownTriggerButton>
      </DropdownMenuTrigger>
      <DropdownMenuContent align={align}>
        <DropdownMenuLabel>Assign this billing account to</DropdownMenuLabel>
        <DropdownMenuSeparator />
        {targets.map((t) => {
          const isSelected = assignees.some(
            (a) => a.ownerType === t.ownerType && a.ownerId === t.ownerId,
          )
          return (
            <DropdownMenuItem
              key={`${t.ownerType}:${t.ownerId}`}
              onSelect={() => assign(billingAccountId, t)}
            >
              <LuCheck
                className={cn(
                  'size-3',
                  isSelected ? 'text-brand' : 'text-transparent',
                )}
              />
              <span>{t.label}</span>
            </DropdownMenuItem>
          )
        })}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

// AssignmentFeedback shows why an assign or detach failed and asks the person
// to confirm a detach.
export function AssignmentFeedback({
  assignments,
}: {
  assignments: BillingAssignments
}) {
  const { assignError, detachError } = assignments
  return (
    <>
      {assignError && (
        <ViewerNotice role="alert" tone="alert">
          {assignError}
        </ViewerNotice>
      )}
      {detachError && (
        <ViewerNotice role="alert" tone="alert">
          {detachError}
        </ViewerNotice>
      )}
      <DetachAssignmentDialog
        target={assignments.detachTarget}
        busy={assignments.detaching}
        onCancel={assignments.cancelDetach}
        onConfirm={assignments.confirmDetach}
      />
    </>
  )
}
