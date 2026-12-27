import { useCallback, useEffect, useState } from 'react'
import { LuPlugZap, LuStar, LuStarOff, LuTrash2 } from 'react-icons/lu'
import { isDesktop } from '@aptre/bldr'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'

import type { StorageBackendInfo } from '@s4wave/sdk/session/session.pb.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { Badge } from '@s4wave/web/ui/badge.js'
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
} from './storage-backend.js'

interface StorageBackendRowProps {
  info: StorageBackendInfo
  isDefault: boolean
}

// StorageBackendRow shows one storage backend with its check result and
// stored size, the upload state of each Space placed on it, and then its check,
// default, and remove actions, which wrap in a narrow column.
export function StorageBackendRow({ info, isDefault }: StorageBackendRowProps) {
  const sessionResource = SessionContext.useContext()
  const session = useResourceValue(sessionResource)
  const [check, setCheck] = useState<StorageCheckView | null>(null)
  const [busy, setBusy] = useState(false)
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
      setCheck(describeStorageCheck(resp.result, !isDesktop))
    }
  }, [id, run, session])

  // Check the bucket once the session is ready, so the row opens with its
  // health and stored size.
  useEffect(() => {
    if (!session) return
    let cancelled = false
    void session
      .checkStorageBackend({ storageBackendId: id })
      .then((resp) => {
        if (!cancelled) {
          setCheck(describeStorageCheck(resp.result, !isDesktop))
        }
      })
      .catch((err: unknown) => {
        if (!cancelled) {
          toast.error(err instanceof Error ? err.message : String(err))
        }
      })
    return () => {
      cancelled = true
    }
  }, [id, session])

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

      {check && (
        <div className="mt-2">
          <StorageCheckResult
            check={check}
            corsRule={buildStorageCorsRule(preset, window.location.origin)}
          />
        </div>
      )}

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
          disabled={busy}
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
              ? "New Spaces use the account's own storage"
              : 'New Spaces store their data in this bucket'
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
