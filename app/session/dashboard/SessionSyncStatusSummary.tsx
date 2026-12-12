import { InfoCard } from '@s4wave/web/ui/InfoCard.js'
import { cn } from '@s4wave/web/style/utils.js'
import { SessionSyncStatusGlyph } from '@s4wave/app/session/SessionSyncStatusButton.js'
import { useSessionSyncStatus } from '@s4wave/app/session/session-sync-status-context.js'

// SessionSyncStatusSummary renders a compact sync status card for SessionDetails.
export function SessionSyncStatusSummary() {
  const status = useSessionSyncStatus()
  return (
    <InfoCard>
      <div
        className="flex flex-col gap-3 md:flex-row md:items-center md:justify-between"
        data-testid="session-sync-status-summary"
      >
        <div className="flex min-w-0 items-start gap-3">
          <div
            className={cn(
              'flex size-8 shrink-0 items-center justify-center rounded-md [&>svg]:size-4',
              status.error && 'bg-destructive/10 text-destructive',
              status.active && 'bg-brand/10 text-brand',
              status.visualState === 'synced' && 'bg-foreground/5 text-brand',
              status.loading && 'bg-foreground/5 text-foreground-alt',
            )}
          >
            <SessionSyncStatusGlyph status={status} />
          </div>
          <div className="min-w-0">
            <div className="text-foreground text-sm font-semibold tracking-tight">
              {status.summaryLabel}
            </div>
            <div className="text-foreground-alt/60 mt-0.5 text-xs">
              {status.detailLabel}
            </div>
          </div>
        </div>
        <dl className="grid grid-cols-2 gap-4 md:w-48">
          <RateFact label="Upload" value={status.uploadRateLabel} />
          <RateFact label="Download" value={status.downloadRateLabel} />
        </dl>
      </div>
    </InfoCard>
  )
}

// RateFact is one transfer rate: a muted 12px label over its value, set in
// tabular numerals so the rate does not jitter as it updates.
function RateFact({ label, value }: { label: string; value: string }) {
  return (
    <div className="min-w-0">
      <dt className="text-foreground-alt text-xs">{label}</dt>
      <dd className="text-foreground truncate text-xs font-medium tabular-nums">
        {value}
      </dd>
    </div>
  )
}
