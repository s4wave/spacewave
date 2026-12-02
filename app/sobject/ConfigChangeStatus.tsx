import { useCallback, useState } from 'react'
import { LuRefreshCw } from 'react-icons/lu'

import type { SOConfigChangeState } from '@s4wave/core/sobject/sobject.pb.js'
import { cn } from '@s4wave/web/style/utils.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { toast } from '@s4wave/web/ui/toaster.js'

import { configChangeView } from './config-change.js'

// ConfigChangeStatus shows where this device's undecided sharing change
// stands: waiting for uploads, being confirmed, or retrying with a Retry now
// action. It renders nothing while no change waits.
export function ConfigChangeStatus({
  change,
  showDetails,
  onRetry,
}: {
  change: SOConfigChangeState | undefined
  showDetails: boolean
  onRetry: () => Promise<unknown>
}) {
  const [retrying, setRetrying] = useState(false)
  const retry = useCallback(async () => {
    setRetrying(true)
    try {
      await onRetry()
    } catch (err) {
      toast.error('Could not retry the sharing change', {
        description: err instanceof Error ? err.message : String(err),
      })
    } finally {
      setRetrying(false)
    }
  }, [onRetry])

  const view = configChangeView(change)
  if (!view) return null
  if (view.state === 'sending') {
    return (
      <p className="text-foreground-alt text-xs" role="status">
        {view.title}
      </p>
    )
  }
  return (
    <div className="space-y-2" role="status">
      <p
        className={cn(
          'text-xs',
          view.state === 'retrying' ? 'text-warning' : 'text-foreground',
        )}
      >
        {view.title}
      </p>
      <p className="text-foreground-alt text-xs">{view.detail}</p>
      {view.state === 'retrying' && showDetails && view.error && (
        <p className="text-foreground-alt text-xs break-words">
          Last error: {view.error}
        </p>
      )}
      {view.state === 'retrying' && (
        <DashboardButton
          icon={<LuRefreshCw className="size-3" aria-hidden />}
          disabled={retrying}
          onClick={() => void retry()}
        >
          Retry now
        </DashboardButton>
      )}
    </div>
  )
}
