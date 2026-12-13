import { cn } from '@s4wave/web/style/utils.js'
import type { BillingAccountInfo } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import {
  billingRenewalText,
  statusLabel,
  intervalLabel,
  subscriptionStatusTextColor,
} from './billing-utils.js'

// BillingAccountCardProps are the props of a BillingAccountCard.
export interface BillingAccountCardProps {
  label: string
  billing: BillingAccountInfo
  onManage: () => void
}

// BillingAccountCard renders a compact billing account card with its status,
// interval, renewal or end date, and a Manage action. A long label wraps
// rather than pushing Manage out of a narrow pane.
export function BillingAccountCard({
  label,
  billing,
  onManage,
}: BillingAccountCardProps) {
  const status = billing.status
  const detail = [
    intervalLabel(billing.billingInterval),
    billingRenewalText(billing),
  ]
    .filter(Boolean)
    .join(' \u00b7 ')

  return (
    <button
      type="button"
      onClick={onManage}
      className="border-foreground/6 bg-background-card/20 hover:border-foreground/12 group flex w-full min-w-0 cursor-pointer items-center gap-3 rounded-md border p-2.5 text-left transition-colors"
    >
      <div className="flex min-w-0 flex-1 flex-col">
        <div className="flex min-w-0 flex-wrap items-center gap-x-2">
          <span className="text-foreground min-w-0 text-xs font-medium break-words">
            {label}
          </span>
          <span className={cn('text-xs', subscriptionStatusTextColor(status))}>
            {statusLabel(status)}
          </span>
        </div>
        {detail && (
          <p className="text-foreground-alt/60 mt-0.5 text-xs">{detail}</p>
        )}
      </div>
      <span className="text-brand shrink-0 self-center text-xs">Manage</span>
    </button>
  )
}
