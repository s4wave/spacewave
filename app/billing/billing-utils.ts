import {
  AccountLifecycleState,
  BillingInterval,
  BillingStatus,
} from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'

// statusLabel returns a human-readable label for a billing status.
export function statusLabel(status?: BillingStatus): string {
  switch (status) {
    case BillingStatus.BillingStatus_ACTIVE:
      return 'Active'
    case BillingStatus.BillingStatus_TRIALING:
      return 'No subscription'
    case BillingStatus.BillingStatus_PAST_DUE:
    case BillingStatus.BillingStatus_PAST_DUE_READONLY:
      return 'Past due'
    case BillingStatus.BillingStatus_CANCELED:
      return 'Canceled'
    case BillingStatus.BillingStatus_LAPSED:
      return 'Lapsed'
    case BillingStatus.BillingStatus_DELETED:
      return 'Deleted'
    case BillingStatus.BillingStatus_NONE:
      return 'No subscription'
    default:
      return 'Status unavailable'
  }
}

// intervalLabel returns a human-readable label for a billing interval.
export function intervalLabel(interval?: BillingInterval): string {
  switch (interval) {
    case BillingInterval.BillingInterval_MONTH:
      return 'Monthly'
    default:
      return ''
  }
}

// isStatusActive returns true for paid subscriptions.
export function isStatusActive(status?: BillingStatus): boolean {
  return status === BillingStatus.BillingStatus_ACTIVE
}

// isStatusPastDue returns true for past-due statuses.
function isStatusPastDue(status?: BillingStatus): boolean {
  return (
    status === BillingStatus.BillingStatus_PAST_DUE ||
    status === BillingStatus.BillingStatus_PAST_DUE_READONLY
  )
}

// deleteBillingAccountDisabledReason explains why a billing account cannot be
// deleted yet.
export function deleteBillingAccountDisabledReason(
  status: BillingStatus | undefined,
  assigneeCount: number,
): string | null {
  if (isStatusPastDue(status)) {
    return 'This billing account has an unpaid balance. Pay it on Stripe before deleting the account.'
  }
  if (
    status !== BillingStatus.BillingStatus_CANCELED &&
    status !== BillingStatus.BillingStatus_NONE
  ) {
    return 'Cancel the subscription before deleting this billing account.'
  }
  if (assigneeCount > 0) {
    return 'Detach this billing account from every account and organization that uses it before deleting it.'
  }
  return null
}

// formatBillingDate formats a billing timestamp in milliseconds as a local
// date.
export function formatBillingDate(
  timestampMs: number | string | bigint,
): string {
  return new Date(Number(timestampMs)).toLocaleDateString()
}

// billingRenewalText says when a billing account's subscription renews or
// ends: Renews on an active plan, Ends once a cancellation is scheduled, and
// Period ends while a balance is due. A plan that has ended says nothing
// beyond its status.
export function billingRenewalText(billing: {
  status?: BillingStatus
  cancelAt?: bigint | number
  currentPeriodEnd?: bigint | number
}): string {
  const at = billing.cancelAt || billing.currentPeriodEnd
  if (!at) return ''
  const date = formatBillingDate(at)
  if (isStatusActive(billing.status)) {
    return billing.cancelAt ? `Ends ${date}` : `Renews ${date}`
  }
  if (isStatusPastDue(billing.status)) return `Period ends ${date}`
  return ''
}

// pressFailureText names what a failed press tried before the error's own
// words, so the owner reads which action failed and why.
export function pressFailureText(tried: string, detail: string): string {
  const reason = detail.trim()
  if (!reason) return tried
  return `${tried} ${/[.!?]$/.test(reason) ? reason : reason + '.'}`
}

// lifecycleStateLabel returns a human-readable label for a billing account
// lifecycle state.
export function lifecycleStateLabel(state?: AccountLifecycleState): string {
  switch (state) {
    case AccountLifecycleState.AccountLifecycleState_ACTIVE:
      return 'Active'
    case AccountLifecycleState.AccountLifecycleState_ACTIVE_WITH_CANCEL_AT_PERIOD_END:
      return 'Cancels at period end'
    case AccountLifecycleState.AccountLifecycleState_CANCELED_GRACE_READONLY:
      return 'Read-only grace period'
    case AccountLifecycleState.AccountLifecycleState_PENDING_DELETE_READONLY:
      return 'Pending deletion'
    case AccountLifecycleState.AccountLifecycleState_LAPSED_READONLY:
      return 'Lapsed'
    case AccountLifecycleState.AccountLifecycleState_DELETED_PENDING_PURGE:
      return 'Deleted'
    case AccountLifecycleState.AccountLifecycleState_DELETED:
      return 'Deleted'
    case AccountLifecycleState.AccountLifecycleState_DISPUTED_HARD_SUSPEND:
      return 'Suspended: payment disputed'
    case undefined:
      return ''
    default:
      return 'Status unavailable'
  }
}

// BillingStatusTone is what a billing status asks of the reader. Settled is
// a paid subscription, the ordinary state. Warning is a balance to resolve.
// Failed is a subscription that has ended. Idle is every other status.
type BillingStatusTone = 'settled' | 'warning' | 'failed' | 'idle'

// billingStatusTone maps a billing status to its tone.
function billingStatusTone(status?: BillingStatus): BillingStatusTone {
  switch (status) {
    case BillingStatus.BillingStatus_ACTIVE:
      return 'settled'
    case BillingStatus.BillingStatus_PAST_DUE:
    case BillingStatus.BillingStatus_PAST_DUE_READONLY:
      return 'warning'
    case BillingStatus.BillingStatus_CANCELED:
    case BillingStatus.BillingStatus_LAPSED:
    case BillingStatus.BillingStatus_DELETED:
      return 'failed'
    default:
      return 'idle'
  }
}

const badgeTones = {
  settled: 'bg-foreground/5 text-foreground',
  warning: 'bg-warning/10 text-warning',
  failed: 'bg-destructive/10 text-destructive',
  idle: 'bg-foreground/5 text-foreground-alt',
} satisfies Record<BillingStatusTone, string>

const textTones = {
  settled: 'text-foreground-alt',
  warning: 'text-warning',
  failed: 'text-destructive',
  idle: 'text-foreground-alt/60',
} satisfies Record<BillingStatusTone, string>

// subscriptionStatusBadgeColor returns the fill and text classes for the chip
// on a billing status. Only a status that needs attention takes a color.
export function subscriptionStatusBadgeColor(status?: BillingStatus): string {
  return badgeTones[billingStatusTone(status)]
}

// subscriptionStatusTextColor returns the text class for a billing status
// written as a label beside a title, with the tones of the chip.
export function subscriptionStatusTextColor(status?: BillingStatus): string {
  return textTones[billingStatusTone(status)]
}
