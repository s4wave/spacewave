import type { ReactNode } from 'react'
import { LuGauge, LuHardDrive } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import { formatBytes } from '@s4wave/web/transform/format-bytes.js'
import type { BillingUsageInfo } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import {
  ViewerNotice,
  ViewerSectionHeading,
} from '@s4wave/web/object/ViewerNotice.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'

import { formatStorageRate } from '../provider/spacewave/pricing.js'
import { useBillingStateContext } from './billing-state-context.js'
import { pressFailureText } from './billing-utils.js'
import { useSpendingLimit } from './useSpendingLimit.js'

const SOFT_USAGE_ALERT_RATIO = 0.8

// formatCount abbreviates an operation count.
function formatCount(n: number): string {
  if (n < 1000) return String(n)
  if (n < 1_000_000) return `${(n / 1000).toFixed(1)}K`
  return `${(n / 1_000_000).toFixed(1)}M`
}

// formatCurrency formats a dollar amount, showing a nonzero sub-cent amount.
function formatCurrency(amount: number): string {
  if (amount > 0 && amount < 0.01) return '<$0.01'
  return `$${amount.toFixed(2)}`
}

// UsageBars shows included storage, unbilled operation counts, and the
// payer's extra storage spending.
export function UsageBars(props: { actions?: ReactNode }) {
  const billingState = useBillingStateContext()
  const usage = billingState.response?.usage
  if (!usage) return null

  // Read the storage and operation counts of the payer.
  const storageUsed = usage.storageBytes ?? 0
  const storageBaseline = usage.storageBaselineBytes ?? 1
  const writeOps = Number(usage.writeOps ?? 0n)
  const readOps = Number(usage.readOps ?? 0n)
  const meteredThroughAt = Number(usage.usageMeteredThroughAt ?? 0n)
  const storageRatio = storageBaseline > 0 ? storageUsed / storageBaseline : 0

  return (
    <section className="space-y-3">
      <div className="border-foreground/8 mt-1 flex flex-wrap items-center justify-between gap-x-2 border-t">
        <ViewerSectionHeading icon={<LuHardDrive />} inset="none" ruled={false}>
          Usage
        </ViewerSectionHeading>
        {props.actions}
      </div>
      {meteredThroughAt > 0 && (
        <div className="text-foreground-alt/60 -mt-2 text-xs">
          Updated through {formatMeteredThrough(meteredThroughAt)}
        </div>
      )}
      {storageRatio >= SOFT_USAGE_ALERT_RATIO && (
        <ViewerNotice testId="usage-storage-alert" role="status" tone="warning">
          {storageRatio >= 1
            ? "You've used all of your included storage."
            : `You've used ${Math.round(storageRatio * 100)}% of your included storage.`}
        </ViewerNotice>
      )}
      <UsageBar
        label="Storage"
        used={storageUsed}
        baseline={storageBaseline}
        formatValue={formatBytes}
      />
      <div className="text-foreground-alt/70 flex flex-wrap justify-between gap-x-3 gap-y-0.5 text-xs tabular-nums">
        <span>Writes {formatCount(writeOps)}</span>
        <span>Reads {formatCount(readOps)}</span>
        <span className="text-foreground-alt/60">Not billed</span>
      </div>
      <ExtraStoragePanel usage={usage} />
    </section>
  )
}

// ExtraStoragePanel shows the payer's extra storage limit, the payer's spending
// this period, and the control that changes the limit.
function ExtraStoragePanel({ usage }: { usage: BillingUsageInfo }) {
  const billingState = useBillingStateContext()
  const spending = useSpendingLimit(usage)
  const { offer } = spending

  // Read the limit, spending, and period of the payer.
  const storageUsed = usage.storageBytes ?? 0
  const storageBaseline = usage.storageBaselineBytes ?? 1
  const overageLimit = (usage.overageLimitCents ?? 0) / 100
  const accrued = Number(usage.accruedOverageMicrodollars ?? 0n) / 1_000_000
  const periodStart = Number(usage.currentPeriodStart ?? 0n)
  const periodEnd = Number(usage.currentPeriodEnd ?? 0n)
  const paused = accrued >= overageLimit && storageUsed >= storageBaseline

  return (
    <div className="border-foreground/8 space-y-3 rounded-md border p-3">
      {spending.consentDialog}
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="min-w-0">
          <div className="text-foreground text-xs font-medium">
            Extra storage
          </div>
          <div className="text-foreground-alt/60 text-xs">
            {overageLimit
              ? `${formatCurrency(overageLimit)} monthly limit`
              : 'Off'}{' '}
            · {formatStorageRate(offer.storageMicrodollarsPerGibMonth)}
          </div>
        </div>
        {billingState.selfServiceAllowed && (
          <DashboardButton
            icon={<LuGauge aria-hidden className="size-3" />}
            disabled={spending.saving || !spending.canChange}
            onClick={() => void spending.changeLimit()}
          >
            {spending.saving ? 'Saving…' : 'Change limit'}
          </DashboardButton>
        )}
      </div>
      <dl className="flex flex-wrap gap-2">
        <SpendingStat label="Spent so far" value={formatCurrency(accrued)} />
        <SpendingStat
          label="Left to spend"
          value={formatCurrency(Math.max(0, overageLimit - accrued))}
        />
        <SpendingStat
          label="Most you'll pay"
          value={formatCurrency(offer.monthlyPriceCents / 100 + overageLimit)}
          detail="before tax"
        />
      </dl>
      {periodEnd > 0 && (
        <div className="text-foreground-alt/60 text-xs">
          This period: {formatPeriodDate(periodStart)} –{' '}
          {formatPeriodDate(periodEnd)} · Spending resets{' '}
          {formatResetTime(periodEnd)}
        </div>
      )}
      {paused && (
        <ViewerNotice
          testId="usage-uploads-paused"
          role="status"
          tone="warning"
        >
          Uploads are paused because you reached your extra storage limit. Raise
          the limit or wait for the next period. Charges so far are still due.
        </ViewerNotice>
      )}
      <p className="text-foreground-alt/60 text-xs leading-relaxed">
        Storage above your included amount is measured hourly. Reads and writes
        are not billed, but are rate limited to keep the service fast. One GiB
        is 1,073,741,824 bytes.
      </p>
      {spending.error && (
        <ViewerNotice testId="usage-limit-error" role="alert" tone="alert">
          {pressFailureText("Couldn't change the limit.", spending.error)}
        </ViewerNotice>
      )}
    </div>
  )
}

// formatPeriodDate formats a period boundary as a short date.
function formatPeriodDate(value: number): string {
  return new Date(value).toLocaleDateString(undefined, {
    month: 'short',
    day: 'numeric',
    year: 'numeric',
  })
}

// formatResetTime formats the spending reset as a date and time.
function formatResetTime(value: number): string {
  return new Date(value).toLocaleString(undefined, {
    dateStyle: 'medium',
    timeStyle: 'short',
  })
}

// formatMeteredThrough formats the metering watermark as a local date and
// time.
function formatMeteredThrough(value: number): string {
  return new Date(value).toLocaleString(undefined, {
    dateStyle: 'medium',
    timeStyle: 'short',
  })
}

// SpendingStat renders one labeled amount of the extra storage panel.
function SpendingStat(props: {
  label: string
  value: string
  detail?: string
}) {
  return (
    <div className="bg-foreground/4 min-w-24 flex-1 rounded-md px-2.5 py-2">
      <dt className="text-foreground-alt/60 text-xs">{props.label}</dt>
      <dd className="text-foreground text-sm font-medium tabular-nums">
        {props.value}
        {props.detail && (
          <span className="text-foreground-alt/60 ml-1 text-xs font-normal whitespace-nowrap">
            {props.detail}
          </span>
        )}
      </dd>
    </div>
  )
}

// UsageBar renders one usage meter against its included amount. The fill is
// neutral until use reaches the ratio that raises the included storage alert,
// then takes the warning color, so the bar and the alert change together.
function UsageBar(props: {
  label: string
  used: number
  baseline: number
  formatValue: (n: number) => string
}) {
  const ratio = props.baseline > 0 ? props.used / props.baseline : 0
  const pct = Math.min(ratio * 100, 100)
  const barClassName =
    ratio >= SOFT_USAGE_ALERT_RATIO ? 'bg-warning' : 'bg-foreground/60'

  return (
    <div>
      <div className="mb-1 flex flex-wrap items-center justify-between gap-x-2">
        <span className="text-foreground-alt/70 text-xs">{props.label}</span>
        <span className="text-foreground-alt/60 text-xs tabular-nums">
          {props.formatValue(props.used)} / {props.formatValue(props.baseline)}
        </span>
      </div>
      <meter
        className="sr-only"
        aria-label={props.label}
        aria-valuetext={`${props.formatValue(props.used)} of ${props.formatValue(props.baseline)}`}
        min={0}
        max={props.baseline}
        value={Math.min(props.used, props.baseline)}
      />
      <div
        aria-hidden
        className="bg-foreground/8 h-1.5 w-full overflow-hidden rounded-full"
      >
        <div
          className={cn('progress-fill h-full rounded-full', barClassName)}
          style={{ '--progress-width': `${pct}%` }}
        />
      </div>
    </div>
  )
}
