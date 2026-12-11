import { useCallback, useState } from 'react'
import {
  LuCircleCheck,
  LuCloudDownload,
  LuHardDrive,
  LuTriangleAlert,
} from 'react-icons/lu'
import { isDesktop } from '@aptre/bldr'

import {
  useResource,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import type { InspectObjectStorageResponse } from '@s4wave/sdk/world/world.pb.js'
import { formatBytes } from '@s4wave/web/transform/TransformConfigDisplay.js'
import { CopyButton } from '@s4wave/web/ui/CopyButton.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'
import { InfoCard } from '@s4wave/web/ui/InfoCard.js'

import { LensFailure, LensNote } from './LensNote.js'

// useObjectStorage inspects how much of an object's data local storage holds.
// With fetchMissing the server first asks peers for the missing blocks.
export function useObjectStorage(
  world: Resource<IWorldState>,
  objectKey: string,
  fetchMissing: boolean,
): Resource<InspectObjectStorageResponse> {
  return useResource(
    world,
    async (state, signal) =>
      state
        ? await state.inspectObjectStorage({ objectKey, fetchMissing }, signal)
        : null,
    [objectKey, fetchMissing],
  )
}

// ObjectStorageLensProps are the props of ObjectStorageLens.
export interface ObjectStorageLensProps {
  // world is the World holding the object.
  world: Resource<IWorldState>
  objectKey: string
  // offline is set while the connection is down; Fetch missing hides.
  offline: boolean
}

/**
 * ObjectStorageLens shows whether the object's data is stored on this device:
 * Available offline, or how many blocks are missing, with the stored block
 * count and size. While blocks are missing and the connection is up it offers
 * Fetch missing, which asks peers for them and checks again.
 */
export function ObjectStorageLens({
  world,
  objectKey,
  offline,
}: ObjectStorageLensProps) {
  const [fetchMissing, setFetchMissing] = useState(false)
  const storage = useObjectStorage(world, objectKey, fetchMissing)
  const handleFetch = useCallback(() => {
    if (fetchMissing) {
      storage.retry()
      return
    }
    setFetchMissing(true)
  }, [fetchMissing, storage])

  return (
    <section aria-label="Storage">
      <div className="mb-2 flex items-center justify-between">
        <h2 className="text-foreground flex items-center gap-2 text-xs font-medium select-none">
          <LuHardDrive aria-hidden className="size-3.5" />
          Storage
        </h2>
      </div>
      <InfoCard compact>
        <StorageBody
          storage={storage}
          offline={offline}
          fetching={fetchMissing}
          onFetch={handleFetch}
        />
      </InfoCard>
    </section>
  )
}

// StorageBody draws the inspection's state, or its report.
function StorageBody({
  storage,
  offline,
  fetching,
  onFetch,
}: {
  storage: Resource<InspectObjectStorageResponse>
  offline: boolean
  fetching: boolean
  onFetch: () => void
}) {
  if (storage.loading) {
    return (
      <LensNote>
        {fetching
          ? 'Asking peers for missing blocks…'
          : 'Checking local storage…'}
      </LensNote>
    )
  }
  const value = storage.value
  if (!value) {
    if (offline) return <LensNote>Offline: reconnecting</LensNote>
    if (storage.error) {
      return (
        <LensFailure onRetry={storage.retry}>
          Could not check storage
        </LensFailure>
      )
    }
    return <LensNote>Checking local storage…</LensNote>
  }

  return (
    <StorageReport
      value={value}
      offline={offline}
      fetching={fetching}
      onFetch={onFetch}
    />
  )
}

// StorageReport draws an arrived inspection: the verdict, the counts, the
// missing refs and the actions that recover them.
function StorageReport({
  value,
  offline,
  fetching,
  onFetch,
}: {
  value: InspectObjectStorageResponse
  offline: boolean
  fetching: boolean
  onFetch: () => void
}) {
  const missing = Number(value.missingCount ?? 0n)
  const stored = value.storedBlocks ?? 0n
  const refs = value.missingRefs ?? []
  return (
    <div className="space-y-3">
      <StorageStatus value={value} missing={missing} />
      {value.emptyRoot ? (
        <LensNote>This object holds no data.</LensNote>
      ) : (
        <FactList>
          <FactRow
            label="Stored blocks"
            value={stored.toLocaleString()}
            kind="text"
            control={null}
          />
          <FactRow
            label="Stored size"
            value={formatBytes(value.storedBytes ?? 0n)}
            kind="text"
            control={null}
          />
        </FactList>
      )}
      {value.truncated && (
        <LensNote>
          Checked the first {stored.toLocaleString()} blocks; the object has
          more.
        </LensNote>
      )}
      {fetching && <FetchedNote fetched={Number(value.fetchedBlocks ?? 0n)} />}
      {refs.length > 0 && <MissingRefs refs={refs} missing={missing} />}
      {missing > 0 && <MissingActions offline={offline} onFetch={onFetch} />}
    </div>
  )
}

// FetchedNote says how many blocks Fetch missing brought from peers.
function FetchedNote({ fetched }: { fetched: number }) {
  return (
    <LensNote>
      {fetched === 1
        ? 'Fetched 1 block from peers.'
        : `Fetched ${fetched.toLocaleString()} blocks from peers.`}
    </LensNote>
  )
}

// MissingActions explains missing blocks in the browser, and offers Fetch
// missing while the connection is up.
function MissingActions({
  offline,
  onFetch,
}: {
  offline: boolean
  onFetch: () => void
}) {
  return (
    <>
      {!isDesktop && (
        <LensNote>
          Blocks go missing when the browser clears this site's storage, or when
          they never finished downloading.
        </LensNote>
      )}
      {!offline && (
        <DashboardButton
          icon={<LuCloudDownload aria-hidden className="size-3.5" />}
          onClick={onFetch}
        >
          Fetch missing
        </DashboardButton>
      )}
    </>
  )
}

// StorageStatus is the one-line verdict: Available offline, or the number
// of missing blocks.
function StorageStatus({
  value,
  missing,
}: {
  value: InspectObjectStorageResponse
  missing: number
}) {
  if (value.offlineComplete) {
    return (
      <p className="text-foreground flex items-center gap-2 text-sm font-medium select-none">
        <LuCircleCheck aria-hidden className="text-brand size-4 shrink-0" />
        Available offline
      </p>
    )
  }
  if (missing > 0) {
    return (
      <p className="text-foreground flex items-center gap-2 text-sm font-medium select-none">
        <LuTriangleAlert aria-hidden className="text-warning size-4 shrink-0" />
        {missing === 1
          ? '1 missing block'
          : `${missing.toLocaleString()} missing blocks`}
      </p>
    )
  }
  return (
    <p className="text-foreground flex items-center gap-2 text-sm font-medium select-none">
      <LuHardDrive aria-hidden className="size-4 shrink-0" />
      No missing blocks found so far
    </p>
  )
}

// MissingRefs lists the sampled missing block refs with a press that copies
// them all.
function MissingRefs({ refs, missing }: { refs: string[]; missing: number }) {
  return (
    <div className="space-y-1">
      <div className="flex items-center justify-between gap-2">
        <h3 className="text-foreground-alt text-xs select-none">
          {missing > refs.length
            ? `Missing blocks (first ${refs.length})`
            : 'Missing blocks'}
        </h3>
        <CopyButton text={refs.join('\n')} label="Copy missing block refs" />
      </div>
      <ul aria-label="Missing blocks" className="space-y-0.5">
        {refs.map((ref) => (
          <li
            key={ref}
            title={ref}
            className="text-foreground-alt truncate font-mono text-xs"
          >
            {ref}
          </li>
        ))}
      </ul>
    </div>
  )
}
