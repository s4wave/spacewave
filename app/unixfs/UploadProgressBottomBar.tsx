import type { IconType } from 'react-icons'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  LuCheck,
  LuCircleAlert,
  LuFile,
  LuFolder,
  LuUpload,
  LuX,
} from 'react-icons/lu'

import { isStorageQuotaError } from '@s4wave/app/session/storage/storage-error.js'
import { BottomBarLevel } from '@s4wave/web/frame/bottom-bar-level.js'
import {
  Popover,
  PopoverAnchor,
  PopoverContent,
} from '@s4wave/web/ui/Popover.js'
import { cn } from '@s4wave/web/style/utils.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { ProgressBar } from '@s4wave/web/ui/loading/ProgressBar.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'

import type {
  UploadEvent,
  UploadManager,
  UploadItem,
} from './useUploadManager.js'

// STARTED_DISMISS_MS and COMPLETED_DISMISS_MS are the auto-dismiss windows for
// the anchored feedback popover. Completion lingers slightly longer so the
// "added" confirmation reads before the popover fades. Both windows are capped
// by the indicator itself unmounting once the manager clears its items.
const STARTED_DISMISS_MS = 3500
const COMPLETED_DISMISS_MS = 5000

// formatBytes formats a byte count into a human-readable string.
function formatBytes(bytes: number, decimals = 1): string {
  if (bytes === 0) return '0 B'
  const k = 1024
  const dm = decimals < 0 ? 0 : decimals
  const sizes = ['B', 'KB', 'MB', 'GB']
  const i = Math.floor(Math.log(bytes) / Math.log(k))
  return parseFloat((bytes / Math.pow(k, i)).toFixed(dm)) + ' ' + sizes[i]
}

function formatUploadError(error: string | undefined): string | undefined {
  if (!error || !isStorageQuotaError(error)) {
    return error
  }
  const available = error.match(/available (\d+) bytes/)
  const required = error.match(/write (\d+) bytes/)
  const headroom = available
    ? ` (${formatBytes(Number(available[1]))} available${
        required ? `, ${formatBytes(Number(required[1]))} needed` : ''
      })`
    : ''
  return `This browser is out of storage${headroom}. Free up space on this device, then retry.`
}

// UploadTotals sums the uploads for the overlay's one line.
interface UploadTotals {
  written: number
  total: number
  percent: number
  counts: { label: string; count: number; failed?: boolean }[]
}

/** uploadTotals counts the uploads by state and sums their bytes. */
function uploadTotals(items: readonly UploadItem[]): UploadTotals {
  const count = (status: UploadItem['status']) =>
    items.filter((item) => item.status === status).length
  const total = items.reduce((sum, item) => sum + item.totalSize, 0)
  const written = items.reduce(
    (sum, item) =>
      sum + (item.status === 'done' ? item.totalSize : item.bytesWritten),
    0,
  )
  return {
    written,
    total,
    percent: total > 0 ? Math.round((written / total) * 100) : 0,
    counts: [
      { label: 'uploading', count: count('uploading') },
      { label: 'queued', count: count('queued') },
      { label: 'completed', count: count('done') },
      { label: 'failed', count: count('error'), failed: true },
    ].filter((state) => state.count > 0),
  }
}

// UploadProgressOverlay renders the list of upload items with progress.
function UploadProgressOverlay({
  uploadManager,
  onOpenStorageHealth,
}: {
  uploadManager: UploadManager
  onOpenStorageHealth?: () => void
}) {
  const { items } = uploadManager
  return (
    <div
      data-testid="upload-progress-overlay"
      className="bg-popover flex h-full min-h-0 w-full flex-col"
    >
      <UploadProgressHeader uploadManager={uploadManager} />
      <UploadProgressSummary items={items} />
      <div
        data-testid="upload-progress-list"
        className="divide-foreground/6 min-h-0 flex-1 divide-y overflow-y-auto"
      >
        {items.map((item) => (
          <UploadItemRow
            key={item.id}
            item={item}
            onCancel={uploadManager.cancelUpload}
            onRetry={uploadManager.retryUpload}
            onOpenStorageHealth={onOpenStorageHealth}
          />
        ))}
      </div>
    </div>
  )
}

// UploadProgressHeader names the overlay and offers the presses on every
// upload at once, each while an upload is left for it.
function UploadProgressHeader({
  uploadManager,
}: {
  uploadManager: UploadManager
}) {
  const { items, clearDone, cancelAll } = uploadManager
  const hasDone = items.some((item) => item.status === 'done')
  const hasOpen = items.some(
    (item) => item.status !== 'done' && item.status !== 'skipped',
  )
  return (
    <div className="border-foreground/8 flex flex-wrap items-center justify-between gap-x-4 gap-y-2 border-b px-4 py-2.5">
      <div className="min-w-0 flex-1 basis-48">
        <h2 className="text-foreground text-sm font-semibold tracking-tight select-none">
          Uploads
        </h2>
        <p className="text-foreground-alt/70 mt-0.5 text-xs">
          You can leave this folder while Spacewave uploads.
        </p>
      </div>
      <div className="flex shrink-0 items-center gap-1.5">
        {hasDone && (
          <DashboardButton icon={null} onClick={clearDone}>
            Clear done
          </DashboardButton>
        )}
        {hasOpen && (
          <DashboardButton
            icon={null}
            variant="destructive"
            onClick={cancelAll}
          >
            Cancel all
          </DashboardButton>
        )}
      </div>
    </div>
  )
}

// UploadProgressSummary draws the uploads as one bar over a line of their
// bytes and states. Only a failure takes a color.
function UploadProgressSummary({ items }: { items: readonly UploadItem[] }) {
  const { written, total, percent, counts } = uploadTotals(items)
  return (
    <div className="border-foreground/8 space-y-2 border-b px-4 py-3">
      <ProgressBar value={percent} />
      <div className="text-foreground-alt/70 flex flex-wrap gap-x-3 gap-y-1 text-xs tabular-nums">
        <span>
          {formatBytes(written)} of {formatBytes(total)}
        </span>
        <span>
          {items.length} {items.length === 1 ? 'item' : 'items'}
        </span>
        {counts.map(({ label, count, failed }) => (
          <span key={label} className={cn(failed && 'text-destructive')}>
            {count} {label}
          </span>
        ))}
      </div>
    </div>
  )
}

/**
 * uploadStatusLabel returns the status text of an upload item. A folder being
 * sent is being created, and the folder's dropped contents wait for creation.
 */
function uploadStatusLabel(item: UploadItem): string {
  switch (item.status) {
    case 'uploading':
      return item.kind === 'directory' ? 'Creating the folder' : 'Uploading'
    case 'queued':
      return 'Queued'
    case 'done':
      return 'Complete'
    case 'waiting':
      return 'Waiting for its folder'
    case 'checking':
      return 'Checking the folder'
    case 'asking':
      return 'Waiting for your answer'
    case 'skipped':
      return 'Skipped'
    default:
      return formatUploadError(item.error) ?? 'Failed'
  }
}

/** UploadItemAction shows the cancel, complete, or dismiss control of an upload item. */
function UploadItemAction({
  item,
  onCancel,
}: {
  item: UploadItem
  onCancel: (id: string) => void
}) {
  const handleCancel = useCallback(() => {
    onCancel(item.id)
  }, [item.id, onCancel])

  if (item.status === 'done') {
    return <LuCheck aria-hidden className="text-foreground-alt size-4" />
  }
  const dismissing = item.status === 'error' || item.status === 'skipped'
  return (
    <button
      type="button"
      className="text-foreground-alt hover:text-foreground focus-ring fine-pointer:before:hidden relative flex size-6 cursor-pointer items-center justify-center rounded transition-colors before:absolute before:-inset-2.5"
      aria-label={`${dismissing ? 'Dismiss' : 'Cancel'} ${item.name}`}
      onClick={handleCancel}
      title={dismissing ? 'Dismiss' : 'Cancel'}
    >
      <LuX aria-hidden className="size-4" />
    </button>
  )
}

/**
 * UploadItemSize shows an item's bytes: a bar while it sends, its size once it
 * is there, and nothing for a folder or an item that waits.
 */
function UploadItemSize({ item }: { item: UploadItem }) {
  if (item.totalSize === 0) return null
  if (item.status === 'done') {
    return (
      <span className="text-foreground-alt/60 shrink-0 text-xs tabular-nums">
        {formatBytes(item.totalSize)}
      </span>
    )
  }
  if (item.status !== 'uploading') return null
  return (
    <ProgressBar
      value={(item.bytesWritten / item.totalSize) * 100}
      rate={`${formatBytes(item.bytesWritten)} of ${formatBytes(item.totalSize)}`}
    />
  )
}

// UploadItemRow renders one upload: its name over its state and path, its
// bytes, and the presses that answer a failure.
function UploadItemRow({
  item,
  onCancel,
  onRetry,
  onOpenStorageHealth,
}: {
  item: UploadItem
  onCancel: (id: string) => void
  onRetry: (id: string) => void
  onOpenStorageHealth?: () => void
}) {
  const failed = item.status === 'error'
  const KindIcon = item.kind === 'directory' ? LuFolder : LuFile
  return (
    <div className="flex items-start gap-3 px-4 py-2.5">
      <span
        aria-hidden
        className="bg-foreground/5 text-foreground-alt/70 flex size-7 shrink-0 items-center justify-center rounded-md"
      >
        <KindIcon className="size-4" />
      </span>
      <div className="min-w-0 flex-1 space-y-1">
        <div
          className="text-foreground truncate text-xs font-medium"
          title={item.name}
        >
          {item.name}
        </div>
        <div className="flex min-w-0 flex-wrap gap-x-2 gap-y-0.5 text-xs">
          <span
            className={cn(
              'max-w-prose min-w-0 break-words',
              failed ? 'text-destructive' : 'text-foreground-alt/70',
            )}
          >
            {uploadStatusLabel(item)}
          </span>
          {item.path !== item.name && (
            <span className="text-foreground-alt/60 min-w-0 truncate font-mono">
              {item.path}
            </span>
          )}
        </div>
        <UploadItemSize item={item} />
        {failed && (
          <div className="flex flex-wrap gap-1.5 pt-1">
            <DashboardButton icon={null} onClick={() => onRetry(item.id)}>
              Retry
            </DashboardButton>
            {isStorageQuotaError(item.error) && onOpenStorageHealth && (
              <DashboardButton icon={null} onClick={onOpenStorageHealth}>
                View storage health
              </DashboardButton>
            )}
          </div>
        )}
      </div>
      <div className="flex size-7 shrink-0 items-center justify-center">
        <UploadItemAction item={item} onCancel={onCancel} />
      </div>
    </div>
  )
}

type UploadFeedbackTone = 'started' | 'complete' | 'errors'

interface UploadFeedbackCopy {
  tone: UploadFeedbackTone
  title: string
  detail: string
}

/** uploadFeedbackCopy returns the tone and text for an upload lifecycle event. */
function uploadFeedbackCopy(feedback: UploadEvent): UploadFeedbackCopy {
  const files = feedback.fileCount === 1 ? 'file' : 'files'
  if (feedback.kind === 'started') {
    return {
      tone: 'started',
      title: `Uploading ${feedback.fileCount} ${files}`,
      detail: 'You can follow the progress here.',
    }
  }
  if (feedback.errorCount > 0) {
    return {
      tone: 'errors',
      title: 'Spacewave couldn’t upload everything',
      detail: `${feedback.fileCount} uploaded, ${feedback.errorCount} failed.`,
    }
  }
  return {
    tone: 'complete',
    title: 'Upload complete',
    detail: `${feedback.fileCount} ${files} added to this folder.`,
  }
}

// feedbackToneClassName colors the tile of the one notification an upload
// raises. A completed upload confirms with success here. In the list of
// uploads a completed row stays neutral, so color there marks only a failure.
const feedbackToneClassName: Record<UploadFeedbackTone, string> = {
  started: 'bg-brand/10 text-brand',
  complete: 'bg-success/10 text-success',
  errors: 'bg-destructive/10 text-destructive',
}

const FeedbackToneIcon: Record<UploadFeedbackTone, IconType> = {
  started: LuUpload,
  complete: LuCheck,
  errors: LuCircleAlert,
}

// UploadFeedbackContent renders the anchored start/completion notification copy.
function UploadFeedbackContent({ feedback }: { feedback: UploadEvent }) {
  const { tone, title, detail } = uploadFeedbackCopy(feedback)
  const ToneIcon = FeedbackToneIcon[tone]

  return (
    <div className="flex items-start gap-3" data-testid="upload-feedback">
      <div
        className={cn(
          'mt-0.5 flex size-8 shrink-0 items-center justify-center rounded-lg',
          feedbackToneClassName[tone],
        )}
      >
        <ToneIcon aria-hidden className="size-4" />
      </div>
      <div className="min-w-0 flex-1">
        <div className="text-foreground text-sm font-semibold">{title}</div>
        <div className="text-foreground-alt/70 mt-0.5 text-xs leading-relaxed">
          {detail}
        </div>
      </div>
    </div>
  )
}

// UploadProgressBottomBar renders an upload progress indicator in the bottom bar.
export function UploadProgressBottomBar({
  uploadManager,
  onOpenStorageHealth,
}: {
  uploadManager: UploadManager
  onOpenStorageHealth?: () => void
}) {
  const totalCount = uploadManager.items.length
  const activeUploading = uploadManager.activeCount
  const doneCount = useMemo(
    () => uploadManager.items.filter((i) => i.status === 'done').length,
    [uploadManager.items],
  )

  // Surface each upload-lifecycle event as a temporary popover anchored to the
  // indicator, then auto-dismiss. Deduping on event id keeps a re-render from
  // reopening a dismissed notification.
  const [feedback, setFeedback] = useState<UploadEvent | null>(null)
  const seenEventIdRef = useRef(0)
  const lastEvent = uploadManager.lastEvent
  useEffect(() => {
    if (!lastEvent || lastEvent.id === seenEventIdRef.current) return
    seenEventIdRef.current = lastEvent.id
    setFeedback(lastEvent)
    const dismissMs =
      lastEvent.kind === 'started' ? STARTED_DISMISS_MS : COMPLETED_DISMISS_MS
    const timer = setTimeout(() => setFeedback(null), dismissMs)
    return () => clearTimeout(timer)
  }, [lastEvent])

  const buttonRender = useCallback(
    (selected: boolean, onClick: () => void, className?: string) => (
      <Popover open={feedback !== null}>
        <PopoverAnchor asChild>
          <button
            type="button"
            onClick={onClick}
            className={cn(
              'focus-ring focus-visible:-outline-offset-2 flex h-full shrink-0 items-center gap-1.5 px-2 text-xs whitespace-nowrap',
              selected && 'text-foreground',
              className,
            )}
          >
            {activeUploading > 0 ? (
              <Spinner size="sm" />
            ) : (
              <LuUpload aria-hidden className="size-3" />
            )}
            {activeUploading > 0
              ? `Uploading ${activeUploading}/${totalCount}`
              : `${doneCount}/${totalCount} uploaded`}
          </button>
        </PopoverAnchor>
        {feedback !== null && (
          <PopoverContent
            side="top"
            align="end"
            sideOffset={6}
            onOpenAutoFocus={(e) => e.preventDefault()}
            onCloseAutoFocus={(e) => e.preventDefault()}
            data-testid="upload-feedback-popover"
            variant="compact"
          >
            <UploadFeedbackContent feedback={feedback} />
          </PopoverContent>
        )}
      </Popover>
    ),
    [activeUploading, totalCount, doneCount, feedback],
  )

  if (totalCount === 0) return null

  return (
    <BottomBarLevel
      id="upload-progress"
      position="right"
      button={buttonRender}
      overlay={
        <UploadProgressOverlay
          uploadManager={uploadManager}
          onOpenStorageHealth={onOpenStorageHealth}
        />
      }
    >
      {null}
    </BottomBarLevel>
  )
}
