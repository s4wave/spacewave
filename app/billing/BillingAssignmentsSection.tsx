import { LuLink, LuUsers } from 'react-icons/lu'

import type { ManagedBillingAccount } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import { ViewerSectionHeading } from '@s4wave/web/object/ViewerNotice.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'

import {
  AssigneeBadges,
  AssignMenu,
  AssignmentFeedback,
} from './AssignmentControls.js'
import { useBillingAssignments } from './useBillingAssignments.js'

export interface BillingAssignmentsSectionProps {
  baId: string
  managedBillingAccount: ManagedBillingAccount | null
  loading?: boolean
  onChanged?: () => void
}

// BillingAssignmentsSection lets the viewer assign the given billing account
// to their personal account or an owned organization, and detach existing
// assignments.
export function BillingAssignmentsSection({
  baId,
  managedBillingAccount,
  loading,
  onChanged,
}: BillingAssignmentsSectionProps) {
  const assignments = useBillingAssignments(onChanged)
  const assignees = managedBillingAccount?.assignees ?? []
  return (
    <section className="space-y-3">
      <ViewerSectionHeading
        icon={<LuUsers />}
        inset="none"
        count={assignees.length || undefined}
      >
        Assigned to
      </ViewerSectionHeading>
      {loading && !managedBillingAccount && (
        <LoadingInline label="Loading assignments" tone="muted" size="sm" />
      )}
      {!loading && assignees.length === 0 && (
        <div className="text-foreground-alt/60 text-xs">
          Nothing uses this billing account yet. Assign it to your account or an
          organization you own.
        </div>
      )}
      {assignees.length > 0 && (
        <div className="flex flex-wrap items-center gap-1.5">
          <AssigneeBadges assignees={assignees} assignments={assignments} />
        </div>
      )}
      <AssignMenu
        billingAccountId={baId}
        assignees={assignees}
        assignments={assignments}
        align="start"
        icon={<LuLink className="size-3" />}
      />
      <AssignmentFeedback assignments={assignments} />
    </section>
  )
}
