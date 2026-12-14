import { type ReactNode, use, useCallback, useState } from 'react'
import {
  LuArrowDown,
  LuArrowUp,
  LuChevronRight,
  LuCircleAlert,
  LuCircleCheck,
  LuCloud,
  LuHardDrive,
} from 'react-icons/lu'

import { SessionRouteContext } from '@s4wave/web/contexts/resource-contexts.js'
import { Button } from '@s4wave/web/ui/button.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'
import { useBottomBarDismissMenu } from '@s4wave/web/frame/bottom-bar-context.js'
import { BottomBarItem } from '@s4wave/web/frame/bottom-bar-item.js'
import { BottomBarLevel } from '@s4wave/web/frame/bottom-bar-level.js'
import {
  Popover,
  PopoverTrigger,
  PopoverContent,
} from '@s4wave/web/ui/Popover.js'
import { cn } from '@s4wave/web/style/utils.js'

import {
  type SessionSyncStatusView,
  type SessionSyncSummary,
} from './SessionSyncStatusContext.js'
import {
  useSessionSyncStatus,
  useSessionSyncSummary,
} from './session-sync-status-context.js'

const menuId = 'session-sync-status'

// SessionSyncStatusButton registers the session sync-status bottom-bar item.
// The button follows the sync summary. Only the open popover follows the
// transfer rates.
export function SessionSyncStatusButton() {
  const dismissMenu = useBottomBarDismissMenu(menuId)
  const status = useSessionSyncSummary()
  const buttonRender = useCallback(
    (selected: boolean, onClick: () => void, className?: string) => (
      <Popover
        open={selected}
        onOpenChange={(open) => (open ? onClick() : dismissMenu())}
      >
        <PopoverTrigger asChild>
          <BottomBarItem
            selected={selected}
            className={cn(
              className,
              status.active && 'text-brand',
              status.error && 'text-destructive',
            )}
            aria-label={status.ariaLabel}
            data-testid="session-sync-status-button"
          >
            <SessionSyncStatusGlyph status={status} />
          </BottomBarItem>
        </PopoverTrigger>
        <PopoverContent side="top" align="end" sideOffset={6} variant="status">
          <SessionSyncStatusPopover />
        </PopoverContent>
      </Popover>
    ),
    [status, dismissMenu],
  )

  return (
    <BottomBarLevel id={menuId} position="right" button={buttonRender}>
      {null}
    </BottomBarLevel>
  )
}

// SessionSyncStatusGlyph is the one icon for a sync state, drawn at the size
// its container sets: a spinner while work runs, an alert on error, and the
// device or cloud that holds the data once settled.
export function SessionSyncStatusGlyph({
  status,
}: {
  status: SessionSyncSummary
}) {
  if (status.loading || status.active) {
    return <Spinner size="sm" />
  }
  if (status.error) {
    return <LuCircleAlert aria-hidden="true" />
  }
  const Icon = status.local ? LuHardDrive : LuCloud
  return <Icon aria-hidden="true" />
}

// SessionSyncStatusSummaryText states the sync summary and its detail, and
// offers Manage billing while an account limit holds this session's uploads.
function SessionSyncStatusSummaryText({
  status,
}: {
  status: SessionSyncStatusView
}) {
  return (
    <div className="min-w-0 flex-1">
      <div className="text-foreground text-sm font-semibold">
        {status.summaryLabel}
      </div>
      <div className="text-foreground-alt mt-0.5 text-xs leading-snug">
        {status.detailLabel}
      </div>
      {status.uploadHold !== 'none' && <ManageBillingButton />}
    </div>
  )
}

function SessionSyncStatusPopover() {
  const status = useSessionSyncStatus()
  const offline = status.localCopies.filter(
    (copy) => copy.status === availableOffline,
  ).length
  return (
    <div
      className="divide-foreground/8 flex flex-col divide-y"
      data-testid="session-sync-status-popover"
    >
      <div className="flex items-start gap-3 p-3">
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
        <SessionSyncStatusSummaryText status={status} />
      </div>

      <SyncSection title="Transfer">
        <TransferRow
          icon={<LuArrowUp />}
          label="Upload"
          rate={status.uploadRateLabel}
          detail={
            status.local
              ? `${status.peerUploadLabel} sent to peers`
              : uploadQueueDetail(status)
          }
        />
        <TransferRow
          icon={<LuArrowDown />}
          label="Download"
          rate={status.downloadRateLabel}
          detail={
            status.local
              ? `${status.peerDownloadLabel} received from peers`
              : `${status.pendingDownloadLabel} queued`
          }
        />
      </SyncSection>

      {status.localCopies.length > 0 && (
        <SyncSection
          title="Spaces on this device"
          aside={`${offline} of ${status.localCopies.length}`}
        >
          <div className="-mr-1 max-h-56 overflow-y-auto pr-1">
            {status.localCopies.map((copy) => (
              <SpaceCopyRow key={copy.id} copy={copy} />
            ))}
          </div>
        </SyncSection>
      )}

      {status.peers.length > 0 && (
        <SyncDisclosure
          title="Linked Sessions"
          aside={`${status.peers.length}`}
        >
          {status.peers.map((peer) => (
            <div
              key={peer.id}
              className="grid-cols-status-row grid gap-x-3 py-1 text-xs"
            >
              <span className="text-foreground truncate">{peer.name}</span>
              <span
                className={cn(
                  peer.state === 'Connected'
                    ? 'text-foreground-alt'
                    : 'text-foreground-alt/60',
                )}
              >
                {peer.state}
              </span>
              <span className="text-foreground-alt/70 col-span-2 truncate tabular-nums">
                {peer.traffic}
              </span>
            </div>
          ))}
        </SyncDisclosure>
      )}

      {!status.local && (
        <SyncDisclosure title="Storage diagnostics">
          <SyncRow label="Ranges" value={status.packRangeLabel} />
          <SyncRow label="Index tail" value={status.packIndexTailLabel} />
          <SyncRow label="Lookup" value={status.packLookupLabel} />
          <SyncRow label="Index cache" value={status.packIndexCacheLabel} />
        </SyncDisclosure>
      )}

      <SyncSection title="Connection">
        <SyncRow
          label={status.local ? 'Network' : 'Account'}
          value={status.transportLabel}
        />
        <SyncRow label="Peers" value={status.p2pLabel} />
        {status.peerError && !status.local && (
          <SyncRow label="Peer error" value={status.peerError} tone="error" />
        )}
        {status.lastError && (
          <SyncRow
            label={status.local ? 'Peer error' : 'Cloud error'}
            value={status.lastError}
            tone="error"
          />
        )}
        <div className="text-foreground-alt/70 pt-1 text-xs">
          {status.lastActivityLabel}
        </div>
      </SyncSection>
    </div>
  )
}

// ManageBillingButton opens the session's billing page from an upload hold.
// The popover draws it only while this session's own upload queue is held, so
// it appears on the Device whose uploads wait, never on another reader's.
function ManageBillingButton() {
  const route = use(SessionRouteContext)
  const dismissMenu = useBottomBarDismissMenu(menuId)
  const navigate = route?.navigate
  const openBilling = useCallback(() => {
    if (!navigate) return
    dismissMenu()
    navigate({ path: 'billing' })
  }, [dismissMenu, navigate])
  if (!navigate) return null
  return (
    <Button
      variant="outline"
      size="xs"
      className="mt-2"
      data-testid="session-sync-manage-billing"
      onClick={openBilling}
    >
      Manage billing
    </Button>
  )
}

// availableOffline is the status of a Space copy that is fully stored here.
const availableOffline = 'Available offline'

// uploadQueueDetail describes queued cloud upload bytes and the upload in
// flight, if any.
function uploadQueueDetail(status: SessionSyncStatusView): string {
  const queued = `${status.pendingUploadLabel} queued`
  if (status.activeUploadLabel === '0 B') return queued
  return `${status.activeUploadLabel} sending · ${queued}`
}

// sectionTitle is the capital group label the session dashboard uses.
const sectionTitle =
  'text-foreground-alt/70 micro-ten font-semibold tracking-widest uppercase select-none'

// SyncSection is one group of the popover under a capital label, with an
// optional muted figure at the label's right edge.
function SyncSection({
  title,
  aside,
  children,
}: {
  title: string
  aside?: string
  children: ReactNode
}) {
  return (
    <section className="px-3 pt-2.5 pb-3">
      <div className="mb-1.5 flex items-baseline justify-between gap-3">
        <h3 className={sectionTitle}>{title}</h3>
        {aside && (
          <span className="text-foreground-alt/70 micro-ten tabular-nums">
            {aside}
          </span>
        )}
      </div>
      {children}
    </section>
  )
}

// SyncDisclosure is a SyncSection whose rows show on request.
function SyncDisclosure({
  title,
  aside,
  children,
}: {
  title: string
  aside?: string
  children: ReactNode
}) {
  const [open, setOpen] = useState(false)
  return (
    <section>
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen(!open)}
        className="hover:bg-foreground/4 focus-visible:ring-brand/60 flex min-h-9 w-full cursor-pointer items-center gap-1.5 px-3 text-left transition-colors focus-visible:ring-1 focus-visible:outline-none focus-visible:ring-inset [@media(pointer:coarse)]:min-h-11"
      >
        <LuChevronRight
          aria-hidden="true"
          className={cn(
            'text-foreground-alt/70 size-3 shrink-0 transition-transform duration-150',
            open && 'rotate-90',
          )}
        />
        <span className={cn(sectionTitle, 'flex-1')}>{title}</span>
        {aside && (
          <span className="text-foreground-alt/70 micro-ten tabular-nums">
            {aside}
          </span>
        )}
      </button>
      {open && <div className="px-3 pb-3">{children}</div>}
    </section>
  )
}

// TransferRow shows one direction's rate beside its icon, with its totals on
// a muted second line.
function TransferRow({
  icon,
  label,
  rate,
  detail,
}: {
  icon: ReactNode
  label: string
  rate: string
  detail: string
}) {
  return (
    <div className="grid-cols-icon-status-row grid items-center gap-x-2 py-1 text-xs">
      <span
        aria-hidden="true"
        className="text-foreground-alt/70 flex items-center [&>svg]:size-3.5"
      >
        {icon}
      </span>
      <span className="text-foreground">{label}</span>
      <span className="text-foreground font-medium tabular-nums">{rate}</span>
      <span className="text-foreground-alt/70 col-span-2 col-start-2 truncate tabular-nums">
        {detail}
      </span>
    </div>
  )
}

// SpaceCopyRow shows one Space's local copy: its name and size, with a check
// when it is fully stored and its state in words otherwise.
function SpaceCopyRow({
  copy,
}: {
  copy: SessionSyncStatusView['localCopies'][number]
}) {
  const [showError, setShowError] = useState(false)
  const stored = copy.status === availableOffline
  const full = copy.status === 'Storage full'
  return (
    <div className="grid-cols-status-row grid items-center gap-x-3 py-1 text-xs">
      <span className="text-foreground truncate" title={copy.name}>
        {copy.name}
      </span>
      {stored ? (
        <LuCircleCheck
          role="img"
          aria-label={copy.status}
          className="text-brand size-3.5"
        />
      ) : (
        <span className={cn(full ? 'text-destructive' : 'text-foreground-alt')}>
          {copy.status}
        </span>
      )}
      <span className="text-foreground-alt/70 col-span-2 truncate tabular-nums">
        {copy.detail}
      </span>
      {copy.error && (
        <div className="col-span-2">
          <button
            type="button"
            aria-expanded={showError}
            onClick={() => setShowError(!showError)}
            className="text-foreground-alt hover:text-foreground focus-visible:ring-brand/60 -mx-1 flex min-h-6 cursor-pointer items-center gap-1 rounded-sm px-1 transition-colors focus-visible:ring-1 focus-visible:outline-none [@media(pointer:coarse)]:min-h-11"
          >
            <LuChevronRight
              aria-hidden="true"
              className={cn(
                'size-3 transition-transform duration-150',
                showError && 'rotate-90',
              )}
            />
            {showError ? 'Hide error' : 'Show error'}
          </button>
          {showError && (
            <p className="text-foreground-alt break-words">{copy.error}</p>
          )}
        </div>
      )}
    </div>
  )
}

function SyncRow({
  label,
  value,
  tone,
}: {
  label: string
  value: string
  tone?: 'error'
}) {
  return (
    <div className="flex items-start justify-between gap-3 py-0.5 text-xs leading-5">
      <span className="text-foreground-alt shrink-0">{label}</span>
      <span
        className={cn(
          'min-w-0 text-right break-words',
          tone === 'error' ? 'text-destructive' : 'text-foreground',
        )}
      >
        {value}
      </span>
    </div>
  )
}
