import {
  useCallback,
  useId,
  useMemo,
  useState,
  type FormEvent,
  type ReactNode,
} from 'react'
import {
  LuArrowDownLeft,
  LuArrowUpRight,
  LuLink,
  LuNetwork,
  LuRotateCw,
  LuUnlink,
} from 'react-icons/lu'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { keyToIRI } from '@s4wave/sdk/world/graph-utils.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { GraphEdgeBucketDirection } from '@s4wave/sdk/world/world.pb.js'
import { RootContext } from '@s4wave/web/contexts/contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/SpaceContainerContext.js'
import { useObjectTypeMetadata } from '@s4wave/web/hooks/useObjectTypeMetadata.js'
import { useWorldQuery } from '@s4wave/web/hooks/useWorldQuery.js'
import { cn } from '@s4wave/web/style/utils.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { InfoCard } from '@s4wave/web/ui/InfoCard.js'
import { Input } from '@s4wave/web/ui/input.js'
import { SegmentedControl } from '@s4wave/web/ui/SegmentedControl.js'

import { RelationGraph } from './RelationGraph.js'
import { graphNodeCap } from './relation-graph.js'
import {
  filterGroups,
  groupRelations,
  nameTypeWith,
  normalizePredicate,
  objectName,
  predicateLabel,
  relationEndKeys,
  relationPredicates,
  relationQuads,
  type NameType,
  type RelationEnd,
  type RelationGroup,
} from './relations.js'

// relationLimit bounds the relations read in each direction of one object.
export const relationLimit = 200

// expansionLimit bounds the relations read in each direction of an expanded
// object, which the graph draws one row further out.
export const expansionLimit = 50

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

// RelationExpansions maps each expanded object's key to its relations.
export type RelationExpansions = ReadonlyMap<string, ObjectRelations>

// RelationsView is how an object's relations show.
export type RelationsView = 'graph' | 'list'

// relationsViewOptions are the choices of how relations show.
const relationsViewOptions = [
  { value: 'graph', label: 'Graph' },
  { value: 'list', label: 'List' },
] as const

// LinkDirection is which end of a new link the open object holds: out when
// it points to the target, in when the target points to it.
export type LinkDirection = 'out' | 'in'

// linkDirectionOptions are the choices of a new link's direction.
const linkDirectionOptions = [
  { value: 'out', label: 'Outgoing' },
  { value: 'in', label: 'Incoming' },
] as const

// NewLink is a link the person asks to add from the open object.
export interface NewLink {
  direction: LinkDirection
  // predicate is the relation as an IRI, such as <glados/pursues>.
  predicate: string
  targetKey: string
}

// RelationEditor writes the open object's relations. Each call resolves once
// the World applied the change and rejects with the World's error.
export interface RelationEditor {
  addLink: (link: NewLink) => Promise<void>
  removeLink: (
    originKey: string,
    group: RelationGroup,
    member: RelationEnd,
  ) => Promise<void>
}

// readObjectRelations reads the relations of each key in both directions, up
// to limit each way, and what the types at both ends declare, in key order.
export async function readObjectRelations(
  state: IWorldState,
  keys: readonly string[],
  limit: number,
  signal?: AbortSignal,
): Promise<ObjectRelations[]> {
  const edges = await state.listGraphEdgeBuckets([...keys], limit, {
    direction: GraphEdgeBucketDirection.BOTH,
    abortSignal: signal,
  })
  const buckets = keys.map((_, i) => edges.buckets?.[i])
  const ends = new Set<string>(keys)
  for (const bucket of buckets) {
    for (const key of relationEndKeys(bucket)) ends.add(key)
  }
  const metadata = await state.getObjectMetadataBatch(
    Array.from(ends),
    signal,
    true,
  )
  const byKey = new Map(metadata.map((md) => [md.objectKey ?? '', md]))
  return keys.map((objectKey, i) => {
    const bucket = buckets[i]
    const self = byKey.get(objectKey)
    return {
      objectKey,
      typeId: self?.typeId ?? '',
      title: self?.declaration?.title ?? '',
      groups: groupRelations(bucket, byKey),
      truncated: !!(bucket?.outgoingTruncated || bucket?.incomingTruncated),
    }
  })
}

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
      const [relations] = await readObjectRelations(
        state,
        [objectKey],
        relationLimit,
        signal,
      )
      return relations
    },
    [objectKey],
  )
}

// useRelationExpansions reads the relations of each expanded object, up to
// expansionLimit each way, in one read per World revision. It keeps the
// previous read while a changed set of keys reads, so expanding one more
// object does not blank the others.
export function useRelationExpansions(
  world: Resource<IWorldState>,
  objectKey: string,
  keys: readonly string[],
): Resource<RelationExpansions> {
  const joined = keys.join('\n')
  return useWorldQuery(
    world,
    async (state, signal): Promise<RelationExpansions> => {
      if (!keys.length) return new Map()
      const read = await readObjectRelations(
        state,
        keys,
        expansionLimit,
        signal,
      )
      return new Map(read.map((r) => [r.objectKey, r]))
    },
    [objectKey, joined],
    { keepWhileLoading: true },
  )
}

// collapseExpansion drops key from the expanded objects with every object
// expanded beneath it. expanded maps each expanded key to the object it was
// expanded from.
export function collapseExpansion(
  expanded: ReadonlyMap<string, string>,
  key: string,
): Map<string, string> {
  const next = new Map(expanded)
  const dropped = [key]
  while (dropped.length) {
    const k = dropped.pop() ?? ''
    next.delete(k)
    for (const [child, parent] of next) {
      if (parent === k) dropped.push(child)
    }
  }
  return next
}

// ObjectRelationsSectionProps are the props of ObjectRelationsSection.
export interface ObjectRelationsSectionProps {
  // world is the World holding the object.
  world: Resource<IWorldState>
  objectKey: string
  // onOpenObject opens a related object; absent where none can open.
  onOpenObject?: (objectKey: string) => void
  // canWrite is set when the person may write the Space's graph.
  canWrite?: boolean
  // offline is set while the connection is down; it defaults to whether the
  // World failed.
  offline?: boolean
}

/**
 * ObjectRelationsSection is an object's relations as a details section: what
 * it points to and what points to it, as a list or a graph. It reads the
 * relations while mounted and names types by the Space's type registry.
 * Pressing a related object opens it; expanding one in the graph reads its
 * own relations. With write permission and a connection it adds and removes
 * links through the World's graph quads.
 */
export function ObjectRelationsSection({
  world,
  objectKey,
  onOpenObject,
  canWrite,
  offline: offlineProp,
}: ObjectRelationsSectionProps) {
  const rootResource = RootContext.useContext()
  const engineId = SpaceContainerContext.useContextSafe()?.spaceState.engineId
  const metadataById = useObjectTypeMetadata(rootResource, engineId)
  const nameType = useMemo(() => nameTypeWith(metadataById), [metadataById])
  const offline = offlineProp ?? !!world.error
  const relations = useObjectRelations(world, objectKey)

  // Track which objects the graph expanded, and from which object.
  const [expanded, setExpanded] = useState<ReadonlyMap<string, string>>(
    () => new Map(),
  )
  const expandedKeys = useMemo(
    () => Array.from(expanded.keys()).toSorted(),
    [expanded],
  )
  const expansions = useRelationExpansions(world, objectKey, expandedKeys)
  const handleToggleExpand = useCallback((key: string, parentKey: string) => {
    setExpanded((prev) => {
      if (prev.has(key)) return collapseExpansion(prev, key)
      if (prev.size >= graphNodeCap) return prev
      return new Map(prev).set(key, parentKey)
    })
  }, [])

  // Write links through the World, reading again where no watch re-reads.
  const state = world.value
  const editor = useMemo<RelationEditor | undefined>(() => {
    if (!canWrite || offline || !state) return undefined
    const refresh = () => {
      if (state.getEngine?.()) return
      relations.retry()
      expansions.retry()
    }
    return {
      addLink: async ({ direction, predicate, targetKey }) => {
        const self = keyToIRI(objectKey)
        const target = keyToIRI(targetKey)
        if (direction === 'out') {
          await state.setGraphQuad(self, predicate, target)
        } else {
          await state.setGraphQuad(target, predicate, self)
        }
        refresh()
      },
      removeLink: async (originKey, group, member) => {
        await Promise.all(
          relationQuads(originKey, group, member).map((quad) =>
            state.deleteGraphQuad(
              quad.subject ?? '',
              quad.predicate ?? '',
              quad.obj ?? '',
              quad.label || undefined,
            ),
          ),
        )
        refresh()
      },
    }
  }, [canWrite, offline, state, objectKey, relations, expansions])

  return (
    <ObjectRelationsPanel
      relations={relations}
      offline={offline}
      nameType={nameType}
      onOpenObject={onOpenObject}
      expansions={expansions}
      expanded={expanded}
      onToggleExpand={state && !world.error ? handleToggleExpand : undefined}
      editor={editor}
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
  // expansions is the read of the expanded objects' relations.
  expansions?: Resource<RelationExpansions>
  // expanded maps each expanded object to the object it was expanded from.
  expanded?: ReadonlyMap<string, string>
  // onToggleExpand expands or collapses an object in the graph; absent hides
  // the expand controls.
  onToggleExpand?: (objectKey: string, parentKey: string) => void
  // editor adds and removes links; absent hides every edit control.
  editor?: RelationEditor
}

/**
 * ObjectRelationsPanel draws a read of an object's relations under a heading
 * with the List and Graph choice: waiting, offline, failed with Retry, none,
 * or the relations. Chips filter the relations by predicate in both views.
 * The graph's family and overflow nodes switch to the list, where every
 * member shows. Given an editor, it offers Add link and a Remove on each
 * listed relation.
 */
export function ObjectRelationsPanel({
  relations,
  offline,
  nameType,
  onOpenObject,
  initialView = 'graph',
  expansions,
  expanded,
  onToggleExpand,
  editor,
}: ObjectRelationsPanelProps) {
  const [view, setView] = useState<RelationsView>(initialView)
  const [hidden, setHidden] = useState<ReadonlySet<string>>(() => new Set())
  const [adding, setAdding] = useState(false)
  const value = relations.value
  const count = value?.groups.reduce((sum, g) => sum + g.members.length, 0) ?? 0
  const expansionValue = expansions?.value

  // List the predicates of every loaded relation for the filter chips.
  const predicates = useMemo(() => {
    const all: RelationGroup[] = [...(value?.groups ?? [])]
    for (const r of expansionValue?.values() ?? []) all.push(...r.groups)
    return relationPredicates(all)
  }, [value, expansionValue])

  const togglePredicate = useCallback((predicate: string) => {
    setHidden((prev) => {
      const next = new Set(prev)
      if (!next.delete(predicate)) next.add(predicate)
      return next
    })
  }, [])

  const editing = !!editor && !!value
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
        <div className="flex items-center gap-1.5">
          {editing && !adding ? (
            <DashboardButton
              icon={<LuLink aria-hidden className="size-3.5" />}
              onClick={() => setAdding(true)}
            >
              Add link
            </DashboardButton>
          ) : null}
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
      </div>
      <InfoCard compact>
        <div className="space-y-2">
          {editing && adding ? (
            <AddLinkForm
              objectKey={value.objectKey}
              predicates={predicates.map((p) => p.predicate)}
              onAdd={editor.addLink}
              onDone={() => setAdding(false)}
            />
          ) : null}
          {predicates.length > 1 && value ? (
            <PredicateChips
              predicates={predicates}
              hidden={hidden}
              onToggle={togglePredicate}
              onShowAll={() => setHidden(new Set())}
            />
          ) : null}
          <RelationsBody
            relations={relations}
            offline={offline}
            view={view}
            nameType={nameType}
            onOpenObject={onOpenObject}
            toList={() => setView('list')}
            hidden={hidden}
            expansions={expansions}
            expanded={expanded}
            onToggleExpand={onToggleExpand}
            editor={editor}
          />
        </div>
      </InfoCard>
    </section>
  )
}

// PredicateChips lists the loaded relations' predicates as toggles; a
// pressed chip shows its relations.
function PredicateChips({
  predicates,
  hidden,
  onToggle,
  onShowAll,
}: {
  predicates: readonly { predicate: string; label: string; count: number }[]
  hidden: ReadonlySet<string>
  onToggle: (predicate: string) => void
  onShowAll: () => void
}) {
  return (
    <div
      role="group"
      aria-label="Filter by relation"
      className="flex flex-wrap items-center gap-1"
    >
      {predicates.map((p) => {
        const shown = !hidden.has(p.predicate)
        return (
          <button
            key={p.predicate}
            type="button"
            aria-pressed={shown}
            title={p.predicate}
            onClick={() => onToggle(p.predicate)}
            className={cn(
              'focus-ring flex h-6 cursor-pointer items-center gap-1 rounded-md border px-2 text-xs transition-colors select-none',
              shown
                ? 'border-foreground/15 bg-foreground/5 text-foreground'
                : 'text-foreground-alt/60 hover:text-foreground-alt border-dashed border-foreground/10',
            )}
          >
            {p.label}
            <span className="text-foreground-alt tabular-nums">{p.count}</span>
          </button>
        )
      })}
      {hidden.size > 0 ? (
        <button
          type="button"
          onClick={onShowAll}
          className="text-foreground-alt hover:text-foreground focus-ring h-6 cursor-pointer rounded-md px-1.5 text-xs transition-colors"
        >
          Show all
        </button>
      ) : null}
    </div>
  )
}

// errorText is the message an edit's failure shows.
function errorText(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

// AddLinkForm asks for a new link's direction, relation and target object,
// adds it, and shows the World's refusal beside the form.
function AddLinkForm({
  objectKey,
  predicates,
  onAdd,
  onDone,
}: {
  objectKey: string
  predicates: readonly string[]
  onAdd: (link: NewLink) => Promise<void>
  onDone: () => void
}) {
  const listId = 'link-predicates-' + useId().replace(/[^a-zA-Z0-9]/g, '')
  const [direction, setDirection] = useState<LinkDirection>('out')
  const [predicate, setPredicate] = useState('')
  const [target, setTarget] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string>()

  const handleSubmit = async (e: FormEvent) => {
    e.preventDefault()
    const pred = normalizePredicate(predicate)
    const targetKey = target.trim()
    if (!pred || !targetKey) {
      setError('Enter a relation and a target object key.')
      return
    }
    if (targetKey === objectKey) {
      setError('Link to another object.')
      return
    }
    setBusy(true)
    setError(undefined)
    try {
      await onAdd({ direction, predicate: pred, targetKey })
      onDone()
    } catch (err) {
      setError('Could not add the link: ' + errorText(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <form
      aria-label="Add link"
      onSubmit={(e) => void handleSubmit(e)}
      className="border-foreground/6 space-y-2 border-b pb-2"
    >
      <div className="flex flex-wrap items-center gap-2">
        <SegmentedControl
          label="Link direction"
          options={linkDirectionOptions}
          value={direction}
          onChange={setDirection}
          className="w-44"
        />
        <span className="text-foreground-alt text-xs">
          {direction === 'out'
            ? 'This object points to the target'
            : 'The target points to this object'}
        </span>
      </div>
      <div className="flex flex-wrap gap-2">
        <Input
          variant="configCompact"
          aria-label="Relation"
          placeholder="Relation, such as glados/pursues"
          list={listId}
          value={predicate}
          disabled={busy}
          onChange={(e) => setPredicate(e.target.value)}
          className="min-w-40 flex-1"
        />
        <datalist id={listId}>
          {predicates.map((p) => (
            <option key={p} value={p}>
              {predicateLabel(p)}
            </option>
          ))}
        </datalist>
        <Input
          variant="configMono"
          aria-label="Target object key"
          placeholder="Target object key"
          value={target}
          disabled={busy}
          onChange={(e) => setTarget(e.target.value)}
          className="min-w-40 flex-1"
        />
      </div>
      {error ? (
        <p role="alert" className="text-destructive text-xs">
          {error}
        </p>
      ) : null}
      <div className="flex justify-end gap-1.5">
        <DashboardButton
          type="button"
          icon={null}
          onClick={onDone}
          disabled={busy}
        >
          Cancel
        </DashboardButton>
        <DashboardButton
          type="submit"
          variant="primary"
          icon={<LuLink aria-hidden className="size-3.5" />}
          disabled={busy}
          aria-busy={busy || undefined}
        >
          {busy ? 'Adding…' : 'Add'}
        </DashboardButton>
      </div>
    </form>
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
  hidden,
  expansions,
  expanded,
  onToggleExpand,
  editor,
}: {
  relations: Resource<ObjectRelations>
  offline: boolean
  view: RelationsView
  nameType: NameType
  onOpenObject?: (objectKey: string) => void
  toList: () => void
  hidden: ReadonlySet<string>
  expansions?: Resource<RelationExpansions>
  expanded?: ReadonlyMap<string, string>
  onToggleExpand?: (objectKey: string, parentKey: string) => void
  editor?: RelationEditor
}) {
  const value = relations.value
  const expansionValue = expansions?.value

  // Filter the open object's and the expanded objects' relations alike.
  const groups = useMemo(
    () => filterGroups(value?.groups ?? [], hidden),
    [value, hidden],
  )
  const expansionGroups = useMemo(() => {
    const out = new Map<string, RelationGroup[]>()
    for (const [key, r] of expansionValue ?? []) {
      out.set(key, filterGroups(r.groups, hidden))
    }
    return out
  }, [expansionValue, hidden])
  const expandedSet = useMemo(() => new Set(expanded?.keys() ?? []), [expanded])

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
  if (!groups.length) {
    return <RelationsNote>No relations match the filter</RelationsNote>
  }

  const open = offline ? undefined : onOpenObject
  return (
    <div className="space-y-2">
      {view === 'graph' ? (
        <RelationGraph
          object={value}
          groups={groups}
          nameType={nameType}
          follow={open}
          toList={toList}
          expanded={expandedSet}
          expansions={expansionGroups}
          onToggleExpand={onToggleExpand}
        />
      ) : (
        <>
          <RelationList
            originKey={value.objectKey}
            groups={groups}
            nameType={nameType}
            open={open}
            onRemove={editor?.removeLink}
          />
          {Array.from(expansionValue?.values() ?? [])
            .filter((r) => expandedSet.has(r.objectKey))
            .map((r) => {
              const shown = expansionGroups.get(r.objectKey) ?? []
              if (!shown.length) return null
              return (
                <div key={r.objectKey} className="pt-1">
                  <h3 className="text-foreground-alt px-1.5 pb-1 text-xs select-none">
                    Relations of{' '}
                    <span className="text-foreground font-medium">
                      {objectName(r)}
                    </span>
                  </h3>
                  <RelationList
                    originKey={r.objectKey}
                    groups={shown}
                    nameType={nameType}
                    open={open}
                    onRemove={editor?.removeLink}
                    label={'Related objects of ' + objectName(r)}
                  />
                </div>
              )
            })}
        </>
      )}
      {value.truncated ? (
        <RelationsNote>
          Showing the first {relationLimit} relations each way
        </RelationsNote>
      ) : null}
      {expansions?.error && !expansionValue ? (
        <div className="flex items-center justify-between gap-3">
          <RelationsNote>Could not load expanded relations</RelationsNote>
          <DashboardButton
            icon={<LuRotateCw aria-hidden className="size-3.5" />}
            onClick={expansions.retry}
          >
            Retry
          </DashboardButton>
        </div>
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

// RelationList lists every related object of originKey, outgoing first and
// each direction by relation. A press opens the object. Given onRemove, each
// row offers Remove, which asks once more before it deletes the relation.
function RelationList({
  originKey,
  groups,
  nameType,
  open,
  onRemove,
  label = 'Related objects',
}: {
  originKey: string
  groups: readonly RelationGroup[]
  nameType: NameType
  open?: (objectKey: string) => void
  onRemove?: RelationEditor['removeLink']
  label?: string
}) {
  const [confirming, setConfirming] = useState<string>()
  const [removing, setRemoving] = useState<string>()
  const [error, setError] = useState<string>()

  // Remove the confirmed relation, keeping the row until the World drops it.
  const handleRemove = async (
    rowId: string,
    group: RelationGroup,
    member: RelationEnd,
  ) => {
    if (!onRemove) return
    setRemoving(rowId)
    setError(undefined)
    try {
      await onRemove(originKey, group, member)
      setConfirming(undefined)
    } catch (err) {
      setError('Could not remove the link: ' + errorText(err))
    } finally {
      setRemoving(undefined)
    }
  }

  return (
    <>
      {error ? (
        <p role="alert" className="text-destructive px-1.5 text-xs">
          {error}
        </p>
      ) : null}
      <ul aria-label={label} className="divide-foreground/6 divide-y">
        {groups.flatMap((g) =>
          g.members.map((m) => {
            const rowId = g.id + ' ' + m.objectKey
            const Arrow =
              g.direction === 'out' ? LuArrowUpRight : LuArrowDownLeft
            const name = objectName(m)
            const detail = [nameType(m.typeId), m.state]
              .filter(Boolean)
              .join(' · ')
            return (
              <li key={rowId} className="flex min-w-0 items-center gap-1">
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
                    'focus-ring flex w-full min-w-0 flex-1 items-center gap-2 rounded-md px-1.5 py-1.5 text-left text-xs transition-colors',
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
                {onRemove ? (
                  confirming === rowId ? (
                    <span className="flex shrink-0 items-center gap-1">
                      <button
                        type="button"
                        disabled={removing === rowId}
                        aria-busy={removing === rowId || undefined}
                        onClick={() => void handleRemove(rowId, g, m)}
                        className="text-destructive hover:bg-destructive/10 focus-ring h-6 cursor-pointer rounded-md px-1.5 text-xs font-medium transition-colors disabled:cursor-default"
                      >
                        {removing === rowId ? 'Removing…' : 'Remove'}
                      </button>
                      <button
                        type="button"
                        disabled={removing === rowId}
                        onClick={() => setConfirming(undefined)}
                        className="text-foreground-alt hover:text-foreground focus-ring h-6 cursor-pointer rounded-md px-1.5 text-xs transition-colors"
                      >
                        Keep
                      </button>
                    </span>
                  ) : (
                    <button
                      type="button"
                      aria-label={'Remove link ' + g.label + ' ' + name}
                      title="Remove link"
                      onClick={() => {
                        setError(undefined)
                        setConfirming(rowId)
                      }}
                      className="text-foreground-alt/60 hover:text-destructive hover:bg-destructive/10 focus-ring flex size-6 shrink-0 cursor-pointer items-center justify-center rounded-md transition-colors"
                    >
                      <LuUnlink aria-hidden className="size-3.5" />
                    </button>
                  )
                ) : null}
              </li>
            )
          }),
        )}
      </ul>
    </>
  )
}
