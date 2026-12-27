import { useCallback, useEffect, useState } from 'react'
import {
  LuCloudOff,
  LuPlugZap,
  LuStar,
  LuStarOff,
  LuTrash2,
} from 'react-icons/lu'
import { isDesktop } from '@aptre/bldr'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'

import type { StorageBackendInfo } from '@s4wave/sdk/session/session.pb.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { useOnlineStatus } from '@s4wave/web/hooks/useOnlineStatus.js'
import { Badge } from '@s4wave/web/ui/badge.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { toast } from '@s4wave/web/ui/toast.js'

import { SpaceUploadStatus } from './SpaceUploadStatus.js'
import { StorageCheckResult } from './StorageCheckResult.js'
import {
  buildStorageCorsRule,
  describeStorageCheck,
  formatStorageLocation,
  guessStoragePreset,
  type StorageCheckView,
  type StorageCorsRule,
} from './storage-backend.js'

interface StorageBackendRowProps {
  info: StorageBackendInfo
  isDefault: boolean
}

// BucketCheck is a bucket check's result and whether the browser had a
// connection when it ran.
interface BucketCheck {
  view: StorageCheckView
  online: boolean
}

// BucketStatus shows the last check of a bucket, or why there is none. Offline,
// a failed check says nothing about the bucket, so the connection is named
// instead, and the result is dropped once the connection returns.
function BucketStatus({
  check,
  error,
  online,
  corsRule,
}: {
  check: BucketCheck | null
  error: string
  online: boolean
  corsRule: StorageCorsRule
}) {
  if (check?.view.ok) {
    return <StorageCheckResult check={check.view} />
  }
  if (!online) {
    return (
      <p
        className="text-foreground-alt flex items-center gap-1.5 text-xs"
        role="status"
      >
        <LuCloudOff aria-hidden className="size-3.5 shrink-0" />
        You're offline. Spacewave checks this bucket once you reconnect.
      </p>
    )
  }
  if (error) {
    return (
      <p role="alert" className="text-destructive text-xs break-words">
        Couldn't check this bucket. {error}
      </p>
    )
  }
  if (!check?.online) return <LoadingInline label="Checking" tone="subtle" />
  return <StorageCheckResult check={check.view} corsRule={corsRule} />
}

// StorageBackendRow shows one storage backend with its check result and
// stored size, the upload state of each Space placed on it, and then its check,
// default, and remove actions, which wrap in a narrow column.
export function StorageBackendRow({ info, isDefault }: StorageBackendRowProps) {
  const sessionResource = SessionContext.useContext()
  const session = useResourceValue(sessionResource)
  const [check, setCheck] = useState<BucketCheck | null>(null)
  const [checkError, setCheckError] = useState('')
  const [busy, setBusy] = useState(false)
  const online = useOnlineStatus()
  const [prevOnline, setPrevOnline] = useState(online)
  if (prevOnline !== online) {
    setPrevOnline(online)
    if (checkError) setCheckError('')
  }
  const [confirmRemove, setConfirmRemove] = useState(false)

  const backend = info.backend
  const id = backend?.id ?? ''
  const name = backend?.displayName ?? ''
  const preset = guessStoragePreset(backend?.s3)
  const placed = info.placedSpaces ?? []

  // Run one action at a time. On failure, report the error and return
  // undefined.
  const run = useCallback(async <T,>(action: () => Promise<T>) => {
    setBusy(true)
    try {
      return await action()
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err))
      return undefined
    } finally {
      setBusy(false)
    }
  }, [])

  const handleCheck = useCallback(async () => {
    if (!session) return
    const resp = await run(() =>
      session.checkStorageBackend({ storageBackendId: id }),
    )
    if (resp) {
      setCheckError('')
      setCheck({ view: describeStorageCheck(resp.result, !isDesktop), online })
    }
  }, [id, online, run, session])

  // Check the bucket once the session is ready and each time the network
  // leaves or returns, so the row shows its health and stored size. Nobody
  // pressed anything, so a failure shows in the row instead of a toast.
  useEffect(() => {
    if (!session || !online) return
    let cancelled = false
    void session
      .checkStorageBackend({ storageBackendId: id })
      .then((resp) => {
        if (!cancelled) {
          setCheckError('')
          setCheck({
            view: describeStorageCheck(resp.result, !isDesktop),
            online,
          })
        }
      })
      .catch((err: unknown) => {
        if (!cancelled) {
          setCheck(null)
          setCheckError(err instanceof Error ? err.message : String(err))
        }
      })
    return () => {
      cancelled = true
    }
  }, [id, session, online])

  const handleDefault = useCallback(() => {
    if (!session) return
    void run(() => session.setDefaultStorageBackend(isDefault ? '' : id))
  }, [id, isDefault, run, session])

  const handleRemove = useCallback(() => {
    if (!session) return
    if (!confirmRemove) {
      setConfirmRemove(true)
      return
    }
    void run(() => session.removeStorageBackend(id))
  }, [confirmRemove, id, run, session])

  return (
    <div className="px-3.5 py-3" data-testid="storage-backend-row">
      <div className="flex min-w-0 items-center gap-2">
        <h3 className="text-foreground min-w-0 truncate text-xs font-medium select-none">
          {name}
        </h3>
        {isDefault && <Badge variant="muted">Default</Badge>}
      </div>
      <p
        className="text-foreground-alt/60 mt-0.5 truncate text-xs"
        title={formatStorageLocation(backend?.s3)}
      >
        {formatStorageLocation(backend?.s3)}
      </p>

      <div className="mt-2">
        <BucketStatus
          check={check}
          error={checkError}
          online={online}
          corsRule={buildStorageCorsRule(preset, window.location.origin)}
        />
      </div>

      {placed.length === 0 ? (
        <p className="text-foreground-alt/60 mt-2 text-xs">No Spaces yet.</p>
      ) : (
        <ul className="border-foreground/6 mt-3 space-y-2 border-t pt-3">
          {placed.map((space) => (
            <li key={space.spaceId}>
              <div className="text-foreground truncate text-xs">
                {space.name || space.spaceId}
              </div>
              <SpaceUploadStatus
                sharedObjectId={space.spaceId ?? ''}
                preset={preset}
              />
            </li>
          ))}
        </ul>
      )}

      <div className="mt-3 flex flex-wrap items-center gap-1.5">
        <DashboardButton
          icon={<LuPlugZap className="size-3.5" />}
          onClick={() => void handleCheck()}
          disabled={busy || !online}
        >
          Check
        </DashboardButton>
        <DashboardButton
          icon={
            isDefault ? (
              <LuStarOff className="size-3.5" />
            ) : (
              <LuStar className="size-3.5" />
            )
          }
          onClick={handleDefault}
          disabled={busy}
          title={
            isDefault
              ? "You'll use your account's own storage for new Spaces"
              : "You'll store new Spaces in this bucket"
          }
        >
          {isDefault ? 'Stop using for new Spaces' : 'Use for new Spaces'}
        </DashboardButton>
        <DashboardButton
          icon={<LuTrash2 className="size-3.5" />}
          variant="destructive"
          className="ml-auto"
          onClick={handleRemove}
          onBlur={() => setConfirmRemove(false)}
          disabled={busy || placed.length !== 0}
          title={
            placed.length !== 0
              ? 'Move or delete the Spaces stored here first'
              : undefined
          }
        >
          {confirmRemove ? 'Confirm remove' : 'Remove'}
        </DashboardButton>
      </div>
    </div>
  )
}
