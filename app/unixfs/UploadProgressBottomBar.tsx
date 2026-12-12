import type { IconType } from 'react-icons'
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { LuCheck, LuCircleAlert, LuFolder, LuUpload, LuX } from 'react-icons/lu'

import { isStorageQuotaError } from '@s4wave/app/session/storage/storage-error.js'
import { BottomBarLevel } from '@s4wave/web/frame/bottom-bar-level.js'
import {
  Popover,
  PopoverAnchor,
  PopoverContent,
} from '@s4wave/web/ui/Popover.js'
import { cn } from '@s4wave/web/style/utils.js'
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
        required ? `; ${formatBytes(Number(required[1]))} needed` : ''
      })`
    : ''
  return `Browser storage quota was exceeded${headroom}. Free storage used by this site or device, then retry. Browser cleanup protection does not increase capacity.`
}

// UploadProgressOverlay renders the list of upload items with progress.
function UploadProgressOverlay({
  uploadManager,
  onOpenStorageHealth,
}: {
  uploadManager: UploadManager
  onOpenStorageHealth?: () => void
}) {
  const queuedCount = uploadManager.items.filter(
    (i) => i.status === 'queued',
  ).length
  const activeCount = uploadManager.items.filter(
    (i) => i.status === 'uploading',
  ).length
  const doneCount = uploadManager.items.filter(
    (i) => i.status === 'done',
  ).length
  const errorCount = uploadManager.items.filter(
    (i) => i.status === 'error',
  ).length
  const totalBytes = uploadManager.items.reduce(
    (sum, item) => sum + item.totalSize,
    0,
  )
  const writtenBytes = uploadManager.items.reduce(
    (sum, item) =>
      sum + (item.status === 'done' ? item.totalSize : item.bytesWritten),
    0,
  )
  const overallProgress =
    totalBytes > 0 ? Math.round((writtenBytes / totalBytes) * 100) : 0

  return (
    <div
      data-testid="upload-progress-overlay"
      className="bg-popover flex h-full min-h-0 w-full flex-col"
    >
      <div className="border-popover-border flex flex-wrap items-start justify-between gap-4 border-b px-5 py-4">
        <div className="min-w-0">
          <h2 className="text-foreground text-base font-semibold">Uploads</h2>
          <p className="text-foreground-alt mt-1 text-sm">
            Track file and folder uploads for this UnixFS view.
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {uploadManager.items.some((i) => i.status === 'done') && (
            <button
              type="button"
              className="border-popover-border text-foreground-alt hover:text-foreground rounded-md border px-3 py-1.5 text-sm"
              onClick={uploadManager.clearDone}
            >
              Clear done
            </button>
          )}
          {uploadManager.items.some(
            (i) => i.status !== 'done' && i.status !== 'skipped',
          ) && (
            <button
              type="button"
              className="border-destructive/30 text-destructive hover:text-destructive/80 rounded-md border px-3 py-1.5 text-sm"
              onClick={uploadManager.cancelAll}
            >
              Cancel all
            </button>
          )}
        </div>
      </div>

      <div className="border-popover-border bg-popover-border grid grid-cols-2 gap-px border-b sm:grid-cols-4">
        <SummaryCell label="Overall" value={`${overallProgress}%`} />
        <SummaryCell
          label="Active"
          value={
            activeCount > 0
              ? `${activeCount} uploading`
              : queuedCount > 0
                ? `${queuedCount} queued`
                : 'Idle'
          }
        />
        <SummaryCell label="Completed" value={`${doneCount}`} />
        <SummaryCell label="Failed" value={`${errorCount}`} />
      </div>

      <div className="border-popover-border px-5 py-4">
        <div className="bg-muted h-2 overflow-hidden rounded-full">
          <div
            className="bg-brand progress-fill h-full rounded-full"
            style={{ '--progress-width': `${overallProgress}%` }}
          />
        </div>
        <div className="text-foreground-alt mt-2 flex flex-wrap items-center justify-between gap-2 text-sm">
          <span>
            {formatBytes(writtenBytes)} of {formatBytes(totalBytes)}
          </span>
          <span>{uploadManager.items.length} items</span>
        </div>
      </div>

      <div
        data-testid="upload-progress-list"
        className="min-h-0 flex-1 overflow-y-auto"
      >
        {uploadManager.items.map((item) => (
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

function SummaryCell({ label, value }: { label: string; value: string }) {
  return (
    <div className="bg-popover min-w-0 px-5 py-4">
      <div className="text-foreground-alt tracking-brand-compact text-xs uppercase">
        {label}
      </div>
      <div className="text-foreground mt-1 truncate text-lg font-semibold">
        {value}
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
      className="text-foreground-alt hover:text-foreground flex size-6 items-center justify-center rounded transition-colors"
      onClick={handleCancel}
      title={dismissing ? 'Dismiss' : 'Cancel'}
    >
      <LuX aria-hidden className="size-4" />
    </button>
  )
}

/** UploadItemProgress renders the progress bar with the byte and percent counts. */
function UploadItemProgress({ item }: { item: UploadItem }) {
  const progress =
    item.totalSize > 0
      ? Math.round((item.bytesWritten / item.totalSize) * 100)
      : 0

  return (
    <div className="flex flex-wrap items-center gap-3">
      <div className="bg-muted h-1.5 min-w-40 flex-1 overflow-hidden rounded-full">
        <div
          className="bg-brand progress-fill h-full rounded-full"
          style={{ '--progress-width': `${progress}%` }}
        />
      </div>
      <span className="text-foreground-alt text-xs tabular-nums">
        {formatBytes(
          item.status === 'done' ? item.totalSize : item.bytesWritten,
        )}
        {' / '}
        {formatBytes(item.totalSize)}
      </span>
      <span className="text-foreground-alt text-xs tabular-nums">
        {progress}%
      </span>
    </div>
  )
}

// UploadItemRow renders a single upload item row.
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
  const quotaError = isStorageQuotaError(item.error)

  return (
    <div className="border-popover-border flex items-start gap-3 border-t px-5 py-4 first:border-t-0">
      <div className="bg-muted text-foreground-alt mt-0.5 flex size-9 flex-shrink-0 items-center justify-center rounded-md">
        {item.kind === 'directory' ? (
          <LuFolder aria-hidden className="size-4" />
        ) : (
          <LuUpload aria-hidden className="size-4" />
        )}
      </div>
      <div className="flex min-w-0 flex-1 flex-col gap-2">
        <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
          <span className="text-foreground min-w-0 truncate text-sm font-medium">
            {item.name}
          </span>
          <span className="text-foreground-alt tracking-brand-compact text-xs uppercase">
            {item.kind}
          </span>
          <span
            className={cn(
              'text-xs',
              item.status === 'error'
                ? 'text-destructive'
                : 'text-foreground-alt',
            )}
          >
            {uploadStatusLabel(item)}
          </span>
        </div>
        {item.status === 'error' && (
          <button
            type="button"
            className="text-brand hover:text-brand-highlight w-fit py-1 text-xs font-medium transition-colors"
            onClick={() => onRetry(item.id)}
          >
            Retry
          </button>
        )}
        {quotaError && onOpenStorageHealth && (
          <button
            type="button"
            className="text-brand hover:text-brand-highlight w-fit py-1 text-xs font-medium transition-colors"
            onClick={onOpenStorageHealth}
          >
            View storage health
          </button>
        )}
        <div className="text-foreground-alt truncate text-xs">{item.path}</div>
        <UploadItemProgress item={item} />
      </div>
      <div className="flex size-8 flex-shrink-0 items-center justify-center">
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
      title: 'Upload started',
      detail: `Uploading ${feedback.fileCount} ${files}. Track progress here.`,
    }
  }
  if (feedback.errorCount > 0) {
    return {
      tone: 'errors',
      title: 'Upload finished with errors',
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
              'flex h-full shrink-0 items-center gap-1.5 px-2 text-xs whitespace-nowrap',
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
