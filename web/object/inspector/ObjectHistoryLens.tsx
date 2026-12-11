import { useCallback, useState } from 'react'
import { LuChevronDown, LuHistory } from 'react-icons/lu'

import {
  useResource,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import type {
  ListObjectChangelogResponse,
  ObjectChangelogEntry,
} from '@s4wave/sdk/world/world.pb.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { InfoCard } from '@s4wave/web/ui/InfoCard.js'

import { LensFailure, LensNote } from './LensNote.js'

// HISTORY_PAGE_SIZE is the number of changes one History page lists.
export const HISTORY_PAGE_SIZE = 25

// useObjectChangelogPage lists one page of an object's changes, older than
// the before cursor, or the newest page when before is 0.
export function useObjectChangelogPage(
  world: Resource<IWorldState>,
  objectKey: string,
  before: bigint,
): Resource<ListObjectChangelogResponse> {
  return useResource(
    world,
    async (state, signal) =>
      state
        ? await state.listObjectChangelog(
            { objectKey, beforeSeqno: before, limit: HISTORY_PAGE_SIZE },
            signal,
          )
        : null,
    [objectKey, before],
  )
}

// ObjectHistoryLensProps are the props of ObjectHistoryLens.
export interface ObjectHistoryLensProps {
  // world is the World holding the object.
  world: Resource<IWorldState>
  objectKey: string
  // offline is set while the connection is down.
  offline: boolean
}

/**
 * ObjectHistoryLens lists the recorded changes to the object, newest first,
 * one page at a time with Load more.
 */
export function ObjectHistoryLens({
  world,
  objectKey,
  offline,
}: ObjectHistoryLensProps) {
  const [cursors, setCursors] = useState<bigint[]>([0n])
  const loadMore = useCallback((next: bigint) => {
    setCursors((prev) => (prev.includes(next) ? prev : [...prev, next]))
  }, [])

  return (
    <section aria-label="History">
      <div className="mb-2 flex items-center justify-between">
        <h2 className="text-foreground flex items-center gap-2 text-xs font-medium select-none">
          <LuHistory aria-hidden className="size-3.5" />
          History
        </h2>
      </div>
      <InfoCard compact>
        <div className="space-y-1">
          {cursors.map((before, idx) => (
            <HistoryPage
              key={before.toString()}
              world={world}
              objectKey={objectKey}
              before={before}
              first={idx === 0}
              last={idx === cursors.length - 1}
              offline={offline}
              onLoadMore={loadMore}
            />
          ))}
        </div>
      </InfoCard>
    </section>
  )
}

// HistoryPage draws one page of changes, and Load more on the last page
// while older changes remain.
function HistoryPage({
  world,
  objectKey,
  before,
  first,
  last,
  offline,
  onLoadMore,
}: {
  world: Resource<IWorldState>
  objectKey: string
  before: bigint
  first: boolean
  last: boolean
  offline: boolean
  onLoadMore: (next: bigint) => void
}) {
  const page = useObjectChangelogPage(world, objectKey, before)
  if (page.loading) return <LensNote>Loading history…</LensNote>
  const value = page.value
  if (!value) {
    if (offline) return <LensNote>Offline: reconnecting</LensNote>
    if (page.error) {
      return (
        <LensFailure onRetry={page.retry}>Could not load history</LensFailure>
      )
    }
    return <LensNote>Loading history…</LensNote>
  }

  if (first && value.changelogDisabled) {
    return <LensNote>This Space keeps no change history.</LensNote>
  }
  const entries = value.entries ?? []
  const next = value.nextCursor ?? 0n
  if (first && !entries.length && next === 0n) {
    return <LensNote>No changes recorded.</LensNote>
  }
  return (
    <>
      {entries.length ? (
        <ol className="space-y-1">
          {entries.map((entry) => (
            <HistoryRow key={(entry.seqno ?? 0n).toString()} entry={entry} />
          ))}
        </ol>
      ) : null}
      {last && next !== 0n ? (
        <div className="pt-1">
          <DashboardButton
            icon={<LuChevronDown aria-hidden className="size-3.5" />}
            onClick={() => onLoadMore(next)}
          >
            Load more
          </DashboardButton>
        </div>
      ) : null}
    </>
  )
}

// HistoryRow is one recorded change: what happened and its change number.
function HistoryRow({ entry }: { entry: ObjectChangelogEntry }) {
  const count = entry.changeCount ?? 0
  return (
    <li className="flex items-baseline justify-between gap-3 text-xs">
      <span className="text-foreground min-w-0 truncate" title={entry.summary}>
        {entry.summary}
        {count > 1 ? (
          <span className="text-foreground-alt"> (+{count - 1} more)</span>
        ) : null}
      </span>
      <span className="text-foreground-alt flex shrink-0 items-center gap-2 select-none">
        {!(entry.undoComplete ?? false) ? (
          <span
            className="border-foreground/10 rounded border px-1"
            title="This record lacks the data to undo the change"
          >
            Partial record
          </span>
        ) : null}
        <span className="font-mono">#{(entry.seqno ?? 0n).toString()}</span>
      </span>
    </li>
  )
}
