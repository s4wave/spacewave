import { useCallback } from 'react'
import { LuCreditCard, LuExternalLink, LuRefreshCw, LuX } from 'react-icons/lu'

import { BillingStatus } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import {
  ViewerNotice,
  ViewerSectionHeading,
} from '@s4wave/web/object/ViewerNotice.js'
import { useNavigate } from '@s4wave/web/router/router-context.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'

import type { useBillingAccountCheckout } from '../provider/spacewave/useBillingAccountCheckout.js'
import {
  formatBillingDate,
  isStatusActive,
  pressFailureText,
} from './billing-utils.js'
import { useBillingPortal } from './useBillingPortal.js'
import { usePlanReactivation } from './usePlanReactivation.js'

// PlanControls renders the Plan section: the Stripe billing portal, and the
// cancel and reactivate actions when the viewer may manage the subscription.
export function PlanControls(props: {
  status?: BillingStatus
  cancelAt?: bigint | number
  showSelfService?: boolean
}) {
  const navigate = useNavigate()
  const portal = useBillingPortal()

  const isActive = isStatusActive(props.status)
  const isCanceled = props.status === BillingStatus.BillingStatus_CANCELED
  const isCancelScheduled = isActive && !!props.cancelAt
  const cancelLabel = props.cancelAt ? formatBillingDate(props.cancelAt) : null
  const reactivation = usePlanReactivation(
    !!props.showSelfService && isCanceled,
  )
  const { checkout } = reactivation

  const handleCancel = useCallback(() => {
    navigate({ path: './cancel' })
  }, [navigate])

  return (
    <section className="space-y-3">
      {checkout.consentDialog}
      <ViewerSectionHeading icon={<LuCreditCard />} inset="none">
        Plan
      </ViewerSectionHeading>
      <div className="flex flex-wrap items-center gap-2">
        <DashboardButton
          icon={<LuExternalLink className="size-3" />}
          onClick={() => void portal.open()}
          disabled={!portal.ready || portal.opening}
        >
          {portal.opening ? 'Opening Stripe…' : 'Manage on Stripe'}
        </DashboardButton>
        {props.showSelfService && (
          <SubscriptionActions
            isActive={isActive}
            isCanceled={isCanceled}
            isCancelScheduled={isCancelScheduled}
            reactivating={reactivation.reactivating}
            reactivateBusy={reactivation.busy}
            onCancel={handleCancel}
            onReactivate={() => void reactivation.reactivate()}
          />
        )}
      </div>
      <p className="text-foreground-alt/60 text-xs leading-relaxed">
        Payment methods, invoices and billing history are on Stripe.
        {isCancelScheduled &&
          cancelLabel &&
          ` Your subscription ends on ${cancelLabel}. You keep full access until then.`}
      </p>
      <ReactivationProgress checkout={checkout} />
      <PlanFailure
        testId="plan-portal-error"
        tried="Couldn't open Stripe."
        detail={portal.error}
      />
      <PlanFailure
        testId="plan-reactivate-error"
        tried="Couldn't reactivate the subscription."
        detail={reactivation.error}
      />
      <PlanFailure
        testId="plan-checkout-error"
        tried="Couldn't start Stripe checkout."
        detail={checkout.error}
      />
    </section>
  )
}

// PlanFailure names a failed Plan press before the error's own words, or
// renders nothing while the press has not failed.
function PlanFailure(props: {
  testId: string
  tried: string
  detail: string | null | undefined
}) {
  if (!props.detail) return null
  return (
    <ViewerNotice testId={props.testId} role="alert" tone="alert">
      {pressFailureText(props.tried, props.detail)}
    </ViewerNotice>
  )
}

// SubscriptionActions renders the cancel or reactivate button that fits the
// subscription's state.
function SubscriptionActions(props: {
  isActive: boolean
  isCanceled: boolean
  isCancelScheduled: boolean
  reactivating: boolean
  reactivateBusy: boolean
  onCancel: () => void
  onReactivate: () => void
}) {
  if (props.isCancelScheduled) {
    return (
      <DashboardButton
        icon={<LuRefreshCw className="size-3" />}
        onClick={props.onReactivate}
        disabled={props.reactivateBusy}
      >
        {props.reactivating ? 'Keeping subscription…' : 'Keep subscription'}
      </DashboardButton>
    )
  }
  if (props.isActive) {
    return (
      <DashboardButton
        icon={<LuX className="size-3" />}
        onClick={props.onCancel}
        variant="destructive"
      >
        Cancel subscription
      </DashboardButton>
    )
  }
  if (props.isCanceled) {
    return (
      <DashboardButton
        icon={<LuRefreshCw className="size-3" />}
        onClick={props.onReactivate}
        disabled={props.reactivateBusy}
      >
        {props.reactivating ? 'Reactivating…' : 'Reactivate subscription'}
      </DashboardButton>
    )
  }
  return null
}

// ReactivationProgress tells the viewer that Stripe checkout is pending and
// offers to reopen it.
function ReactivationProgress(props: {
  checkout: ReturnType<typeof useBillingAccountCheckout>
}) {
  const { checkout } = props
  if (!checkout.polling) return null
  return (
    <ViewerNotice
      testId="plan-reactivation-progress"
      role="status"
      tone="brand"
      icon={<LuRefreshCw className="animate-spin" />}
      actions={
        checkout.showRetry ? (
          <DashboardButton
            icon={<LuExternalLink className="size-3" />}
            onClick={checkout.continueCheckout}
          >
            Continue with Stripe
          </DashboardButton>
        ) : null
      }
    >
      Waiting for Stripe to confirm your payment. This page updates on its own.
    </ViewerNotice>
  )
}
