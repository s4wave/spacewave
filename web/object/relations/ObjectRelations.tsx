import { useMemo, useState, type ReactNode } from 'react'
import {
  LuArrowDownLeft,
  LuArrowUpRight,
  LuNetwork,
  LuRotateCw,
} from 'react-icons/lu'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { GraphEdgeBucketDirection } from '@s4wave/sdk/world/world.pb.js'
import { RootContext } from '@s4wave/web/contexts/contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/SpaceContainerContext.js'
import { useObjectTypeMetadata } from '@s4wave/web/hooks/useObjectTypeMetadata.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'
import { cn } from '@s4wave/web/style/utils.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { InfoCard } from '@s4wave/web/ui/InfoCard.js'
import { SegmentedControl } from '@s4wave/web/ui/SegmentedControl.js'

import { RelationGraph } from './RelationGraph.js'
import {
  groupRelations,
  nameTypeWith,
  objectName,
  relationEndKeys,
  type NameType,
  type RelationGroup,
} from './relations.js'

// relationLimit bounds the relations read in each direction of one object.
export const relationLimit = 200

// ObjectRelations is an object and its relations, grouped for the graph and
// the list.
export interface ObjectRelations {
  objectKey: string
  typeId: string
  title: string
  groups: RelationGroup[]
  // truncated is set when the object has relations past the read limit.
  truncated: boolean
}

// RelationsView is how an object's relations show.
export type RelationsView = 'graph' | 'list'

// relationsViewOptions are the choices of how relations show.
const relationsViewOptions = [
  { value: 'graph', label: 'Graph' },
  { value: 'list', label: 'List' },
] as const

// useObjectRelations reads an object's relations in both directions, up to
// relationLimit each way, and what the types at both ends declare, from one
// World revision, again on each revision.
export function useObjectRelations(
  world: Resource<IWorldState>,
  objectKey: string,
): Resource<ObjectRelations> {
  return useWorldQuery(
    world,
    async (state, signal): Promise<ObjectRelations> => {
      const edges = await state.listGraphEdgeBuckets(
        [objectKey],
        relationLimit,
        { direction: GraphEdgeBucketDirection.BOTH, abortSignal: signal },
      )
      const bucket = edges.buckets?.[0]
      const metadata = await state.getObjectMetadataBatch(
        [objectKey, ...relationEndKeys(bucket)],
        signal,
        true,
      )
      const byKey = new Map(metadata.map((md) => [md.objectKey ?? '', md]))
      const self = byKey.get(objectKey)
      return {
        objectKey,
        typeId: self?.typeId ?? '',
        title: self?.declaration?.title ?? '',
        groups: groupRelations(bucket, byKey),
        truncated: !!(bucket?.outgoingTruncated || bucket?.incomingTruncated),
      }
    },
    [objectKey],
  )
}

// ObjectRelationsSectionProps are the props of ObjectRelationsSection.
export interface ObjectRelationsSectionProps {
  // world is the World holding the object.
  world: Resource<IWorldState>
  objectKey: string
  // onOpenObject opens a related object; absent where none can open.
  onOpenObject?: (objectKey: string) => void
}

/**
 * ObjectRelationsSection is an object's relations as a details section: what
 * it points to and what points to it, as a list or a graph. It reads the
 * relations while mounted and names types by the Space's type registry.
 * Pressing a related object opens it.
 */
export function ObjectRelationsSection({
  world,
  objectKey,
  onOpenObject,
}: ObjectRelationsSectionProps) {
  const rootResource = RootContext.useContext()
  const engineId = SpaceContainerContext.useContextSafe()?.spaceState.engineId
  const metadataById = useObjectTypeMetadata(rootResource, engineId)
  const nameType = useMemo(() => nameTypeWith(metadataById), [metadataById])
  const relations = useObjectRelations(world, objectKey)

  return (
    <ObjectRelationsPanel
      relations={relations}
      offline={!!world.error}
      nameType={nameType}
      onOpenObject={onOpenObject}
    />
  )
}

// ObjectRelationsPanelProps are the props of ObjectRelationsPanel.
export interface ObjectRelationsPanelProps {
  relations: Resource<ObjectRelations>
  // offline is set while the connection to the World is down.
  offline: boolean
  nameType: NameType
  onOpenObject?: (objectKey: string) => void
  // initialView is how the relations first show.
  initialView?: RelationsView
}

/**
 * ObjectRelationsPanel draws a read of an object's relations under a heading
 * with the List and Graph choice: waiting, offline, failed with Retry, none,
 * or the relations. The graph's family and overflow nodes switch to the list,
 * where every member shows.
 */
export function ObjectRelationsPanel({
  relations,
  offline,
  nameType,
  onOpenObject,
  initialView = 'graph',
}: ObjectRelationsPanelProps) {
  const [view, setView] = useState<RelationsView>(initialView)
  const value = relations.value
  const count = value?.groups.reduce((sum, g) => sum + g.members.length, 0) ?? 0

  return (
    <section aria-label="Relations">
      <div className="mb-2 flex items-center justify-between gap-2">
        <h2 className="text-foreground flex items-center gap-2 text-xs font-medium select-none">
          <LuNetwork aria-hidden className="size-3.5" />
          Relations
          {count > 0 ? (
            <span className="text-foreground-alt font-normal tabular-nums">
              {count.toLocaleString()}
            </span>
          ) : null}
        </h2>
        {count > 0 ? (
          <SegmentedControl
            label="Show relations as"
            options={relationsViewOptions}
            value={view}
            onChange={setView}
            className="w-32"
          />
        ) : null}
      </div>
      <InfoCard compact>
        <RelationsBody
          relations={relations}
          offline={offline}
          view={view}
          nameType={nameType}
          onOpenObject={onOpenObject}
          toList={() => setView('list')}
        />
      </InfoCard>
    </section>
  )
}

// RelationsBody draws the read's state, or the relations as the chosen view.
function RelationsBody({
  relations,
  offline,
  view,
  nameType,
  onOpenObject,
  toList,
}: {
  relations: Resource<ObjectRelations>
  offline: boolean
  view: RelationsView
  nameType: NameType
  onOpenObject?: (objectKey: string) => void
  toList: () => void
}) {
  const value = relations.value
  if (!value) {
    if (offline) return <RelationsNote>Offline: reconnecting</RelationsNote>
    if (relations.error) {
      return (
        <div className="flex items-center justify-between gap-3">
          <RelationsNote>Could not load relations</RelationsNote>
          <DashboardButton
            icon={<LuRotateCw aria-hidden className="size-3.5" />}
            onClick={relations.retry}
          >
            Retry
          </DashboardButton>
        </div>
      )
    }
    return <RelationsNote>Loading relations…</RelationsNote>
  }
  if (!value.groups.length) return <RelationsNote>No relations</RelationsNote>

  const open = offline ? undefined : onOpenObject
  return (
    <div className="space-y-2">
      {view === 'graph' ? (
        <RelationGraph
          object={value}
          groups={value.groups}
          nameType={nameType}
          follow={open}
          toList={toList}
        />
      ) : (
        <RelationList groups={value.groups} nameType={nameType} open={open} />
      )}
      {value.truncated ? (
        <RelationsNote>
          Showing the first {relationLimit} relations each way
        </RelationsNote>
      ) : null}
    </div>
  )
}

// RelationsNote is one muted line of the relations card.
function RelationsNote({ children }: { children: ReactNode }) {
  return (
    <p role="status" className="text-foreground-alt text-xs select-none">
      {children}
    </p>
  )
}

// RelationList lists every related object, outgoing first and each direction
// by relation. A press opens the object.
function RelationList({
  groups,
  nameType,
  open,
}: {
  groups: readonly RelationGroup[]
  nameType: NameType
  open?: (objectKey: string) => void
}) {
  return (
    <ul aria-label="Related objects" className="divide-foreground/6 divide-y">
      {groups.flatMap((g) =>
        g.members.map((m) => {
          const Arrow = g.direction === 'out' ? LuArrowUpRight : LuArrowDownLeft
          const name = objectName(m)
          const detail = [nameType(m.typeId), m.state]
            .filter(Boolean)
            .join(' · ')
          return (
            <li key={g.id + ' ' + m.objectKey}>
              <button
                type="button"
                disabled={!open}
                onClick={() => open?.(m.objectKey)}
                aria-label={[
                  g.label,
                  g.direction === 'out' ? 'outgoing' : 'incoming',
                  name,
                  detail,
                ]
                  .filter(Boolean)
                  .join(', ')}
                className={cn(
                  'focus-ring flex w-full min-w-0 items-center gap-2 rounded-md px-1.5 py-1.5 text-left text-xs transition-colors',
                  'hover:bg-foreground/5 cursor-pointer disabled:cursor-default disabled:hover:bg-transparent',
                )}
              >
                <span className="text-foreground-alt flex w-28 shrink-0 items-center gap-1 truncate">
                  <Arrow aria-hidden className="size-3 shrink-0" />
                  <span className="truncate">{g.label}</span>
                </span>
                <span className="text-foreground min-w-0 flex-1 truncate font-medium">
                  {name}
                </span>
                <span className="text-foreground-alt max-w-2/5 shrink-0 truncate">
                  {detail}
                </span>
              </button>
            </li>
          )
        }),
      )}
    </ul>
  )
}
