import { useCallback } from 'react'
import { LuChevronRight, LuCreditCard } from 'react-icons/lu'
import { cn } from '@s4wave/web/style/utils.js'
import { useSessionNavigate } from '@s4wave/web/contexts/resource-contexts.js'
import { useBillingStateContext } from './billing-state-context.js'
import {
  billingRenewalText,
  statusLabel,
  intervalLabel,
  subscriptionStatusTextColor,
} from './billing-utils.js'

// BillingSummary is a compact billing card for the session details overlay.
export function BillingSummary() {
  const billingState = useBillingStateContext()
  const navigateSession = useSessionNavigate()
  const billing = billingState.response?.billingAccount
  const baId = billing?.id
  const handleManage = useCallback(() => {
    if (baId) {
      navigateSession({ path: `billing/${baId}` })
      return
    }
    navigateSession({ path: 'billing' })
  }, [navigateSession, baId])

  if (!billing) return null

  const status = billing.status
  const detail =
    [intervalLabel(billing.billingInterval), billingRenewalText(billing)]
      .filter(Boolean)
      .join(' \u00b7 ') || 'Manage your subscription'

  return (
    <button
      type="button"
      onClick={handleManage}
      className="border-foreground/10 bg-foreground/5 hover:border-brand/30 hover:bg-brand/5 group flex w-full min-w-0 cursor-pointer items-center gap-3 rounded-md border p-2.5 text-left transition-colors"
    >
      <div className="bg-foreground/10 group-hover:bg-brand/10 flex size-8 shrink-0 items-center justify-center rounded-md transition-colors">
        <LuCreditCard className="text-foreground-alt group-hover:text-brand size-3.5 transition-colors" />
      </div>
      <div className="flex min-w-0 flex-1 flex-col">
        <div className="flex flex-wrap items-center gap-x-2">
          <h4 className="text-foreground text-xs font-medium select-none">
            Billing
          </h4>
          <span className={cn('text-xs', subscriptionStatusTextColor(status))}>
            {statusLabel(status)}
          </span>
        </div>
        <p className="text-foreground-alt text-xs break-words select-none">
          {detail}
        </p>
      </div>
      <LuChevronRight
        aria-hidden
        className="text-foreground-alt/50 group-hover:text-brand size-3.5 shrink-0 transition-colors"
      />
    </button>
  )
}
