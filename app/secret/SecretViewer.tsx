import { useCallback } from 'react'
import { LuKeyRound, LuLockKeyhole, LuShieldCheck } from 'react-icons/lu'

import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { SecretHandle } from '@s4wave/sdk/secret/secret.js'
import { SecretTypeID } from '@s4wave/sdk/secret/secret_typeid.pb.js'
import type { SecretState } from '@s4wave/sdk/secret/secret.pb.js'
import { SharedObjectHealthStatus } from '@s4wave/core/sobject/sobject.pb.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { useObjectName } from '@s4wave/web/object/object-viewer-context.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { cn } from '@s4wave/web/style/utils.js'
import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'
import { InfoCard } from '@s4wave/web/ui/InfoCard.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'

type SecretGrant = SecretState['grantStatus']

/**
 * grantLabel describes a boolean grant flag, or Unknown before the grant arrives.
 */
function grantLabel(
  grant: SecretGrant,
  flag: boolean | undefined,
  yes: string,
  no: string,
): string {
  if (!grant) return 'Not known yet'
  return flag ? yes : no
}

/**
 * kindLabel words a Secret's kind for its owner, such as matrix_access_token
 * as Matrix access token.
 */
function kindLabel(kind: string): string {
  const words = kind.replace(/[_-]+/g, ' ').trim()
  if (!words) return 'Not set'
  return words.charAt(0).toUpperCase() + words.slice(1)
}

/** ProtectedValueCard explains why the secret value is never shown. */
function ProtectedValueCard() {
  return (
    <InfoCard
      icon={<LuLockKeyhole className="text-brand size-4" />}
      title="Protected value"
    >
      <div
        aria-label="Hidden value"
        className="border-foreground/8 bg-background-dark text-foreground tracking-brand-wide overflow-hidden rounded-md border px-3 py-2 font-mono text-sm"
      >
        ••••••••••••
      </div>
      <p className="text-foreground-alt/60 mt-2 text-xs leading-relaxed">
        The value always stays hidden here. To check or replace it, use the
        feature that uses this secret.
      </p>
    </InfoCard>
  )
}

/** SecretMetadataCard lists the redacted secret fields. */
function SecretMetadataCard({
  secret,
  objectKey,
}: {
  secret: SecretState['secret']
  objectKey: string
}) {
  return (
    <InfoCard title="Details">
      <FactList>
        <FactRow
          kind="text"
          label="Name"
          value={secret?.displayName || 'Unnamed secret'}
          control={null}
        />
        <FactRow
          kind="text"
          label="Type"
          value={kindLabel(secret?.kind ?? '')}
          control={null}
        />
        {objectKey ? (
          <FactRow label="Key" value={objectKey} />
        ) : (
          <FactRow kind="text" label="Key" value="Not known" control={null} />
        )}
        {secret?.nestedSharedObjectId ? (
          <FactRow label="Storage ID" value={secret.nestedSharedObjectId} />
        ) : (
          <FactRow
            kind="text"
            label="Storage ID"
            value="Not set up yet"
            control={null}
          />
        )}
        <FactRow
          kind="text"
          label="Created"
          value={formatTimestamp(secret?.createdAt)}
          control={null}
        />
        <FactRow
          kind="text"
          label="Updated"
          value={formatTimestamp(secret?.updatedAt)}
          control={null}
        />
      </FactList>
    </InfoCard>
  )
}

/**
 * SecretAccessCard reports who can read the value once its storage is open.
 */
function SecretAccessCard({
  grant,
  healthStatus,
}: {
  grant: SecretGrant
  healthStatus: SharedObjectHealthStatus
}) {
  return (
    <InfoCard
      icon={<LuShieldCheck className="text-foreground-alt size-4" />}
      title="Access"
    >
      {healthStatus === SharedObjectHealthStatus.READY ? (
        <div className="flex flex-wrap gap-x-4 gap-y-3">
          <Metadata
            label="Value"
            value={grantLabel(
              grant,
              grant?.readable,
              'You can read it',
              'You cannot read it',
            )}
          />
          <Metadata
            label="Your access"
            value={grantLabel(
              grant,
              grant?.participant,
              'Granted',
              'Not granted',
            )}
          />
          <Metadata
            label="Access grants"
            value={grant ? String(grant.grantCount ?? 0) : 'Not known yet'}
          />
        </div>
      ) : (
        <Metadata
          label="Value storage"
          value={formatHealthStatus(healthStatus)}
        />
      )}
      <p className="text-foreground-alt/60 mt-3 text-xs leading-relaxed">
        Checking access never shows or copies the value.
      </p>
    </InfoCard>
  )
}

/** SecretDetails shows the protected value, metadata, and access cards. */
function SecretDetails({
  state,
  objectKey,
}: {
  state: SecretState
  objectKey: string
}) {
  const healthStatus = state.health?.status ?? SharedObjectHealthStatus.UNKNOWN

  return (
    <div className="mx-auto flex w-full max-w-3xl flex-col gap-4">
      <ProtectedValueCard />
      <SecretMetadataCard secret={state.secret} objectKey={objectKey} />
      <SecretAccessCard grant={state.grantStatus} healthStatus={healthStatus} />
    </div>
  )
}

/**
 * SecretBody renders the state stream's status, or the details once the state
 * is read. A failure never shows the stream's error text, which could carry
 * more than the redacted state does.
 */
function SecretBody({
  error,
  loading,
  state,
  retry,
  objectKey,
}: {
  error: Error | null | undefined
  loading: boolean
  state: SecretState | undefined
  retry: () => void
  objectKey: string
}) {
  if (error) {
    return (
      <ViewerStatus
        state="failed"
        message="Could not load this Secret's details. Try again."
        retry={retry}
      />
    )
  }
  if (!state) {
    return loading ? (
      <ViewerStatus state="waiting" what="this Secret's details" />
    ) : (
      <ViewerStatus
        state="failed"
        message="This Secret has no details to show yet."
        retry={retry}
      />
    )
  }
  return (
    <>
      <StorageNotice status={state.health?.status} />
      <div className="viewer-inset">
        <SecretDetails state={state} objectKey={objectKey} />
      </div>
    </>
  )
}

// SecretViewer displays only the browser-safe metadata stream. Payload reads
// require a separate peer-authenticated challenge and are deliberately absent.
export function SecretViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  // Open the secret's typed handle by its key.
  const objectKey = getObjectKey(objectInfo)
  const handle = useAccessTypedHandle(
    worldState,
    objectKey,
    SecretHandle,
    SecretTypeID,
  )
  const streamFactory = useCallback(
    (secret: SecretHandle, signal: AbortSignal) => secret.watchState(signal),
    [],
  )
  const stateResource = useStreamingResource(handle, streamFactory, [])
  const state: SecretState | undefined = stateResource.value ?? undefined
  useObjectName(state?.secret?.displayName)
  const title = stateResource.error ? 'Secret' : state?.secret?.displayName

  return (
    <div className="bg-background-primary flex h-full w-full flex-col">
      <ViewerBar icon={<LuKeyRound />} title={title || 'Secret'} />
      <div className="min-h-0 flex-1 overflow-auto">
        <SecretBody
          error={stateResource.error}
          loading={stateResource.loading}
          state={state}
          retry={stateResource.retry}
          objectKey={objectKey}
        />
      </div>
    </div>
  )
}

/**
 * StorageNotice says when the value's storage is unavailable, so the access
 * shown may be out of date. Opening and ready storage need no notice.
 */
function StorageNotice({
  status,
}: {
  status: SharedObjectHealthStatus | undefined
}) {
  if (status === SharedObjectHealthStatus.DEGRADED) {
    return (
      <ViewerNotice testId="secret-storage-notice" role="status" tone="warning">
        Some of this Secret's storage is unavailable, so its access may be out
        of date.
      </ViewerNotice>
    )
  }
  if (status === SharedObjectHealthStatus.CLOSED) {
    return (
      <ViewerNotice testId="secret-storage-notice" role="status" tone="warning">
        This Secret's storage is closed, so its access cannot be checked.
      </ViewerNotice>
    )
  }
  return null
}

/** Metadata is one labelled access fact. */
function Metadata({
  label,
  value,
  mono = false,
}: {
  label: string
  value: string
  mono?: boolean
}) {
  return (
    <div className="min-w-0 flex-1 basis-36">
      <p className="text-foreground-alt/60 text-xs">{label}</p>
      <p
        className={cn(
          'text-foreground mt-0.5 text-xs break-words',
          mono ? 'font-mono' : 'font-medium',
        )}
      >
        {value}
      </p>
    </div>
  )
}

/** formatHealthStatus words the value storage's state for its owner. */
function formatHealthStatus(status: SharedObjectHealthStatus): string {
  switch (status) {
    case SharedObjectHealthStatus.LOADING:
      return 'Opening…'
    case SharedObjectHealthStatus.DEGRADED:
      return 'Partly unavailable'
    case SharedObjectHealthStatus.CLOSED:
      return 'Closed'
    default:
      return 'Not known yet'
  }
}

/** formatTimestamp words a time, or Not recorded when it is missing. */
function formatTimestamp(value: Date | undefined): string {
  if (!value) return 'Not recorded'
  return value.toLocaleString()
}
