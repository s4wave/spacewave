import { useEffect, useEffectEvent, useId, useMemo, useState } from 'react'
import {
  LuArrowDownLeft,
  LuArrowLeft,
  LuArrowUpRight,
  LuExternalLink,
  LuPlus,
  LuSearch,
  LuWifiOff,
} from 'react-icons/lu'

import {
  ViewerBar,
  type ViewerBarAction,
  type ViewerBarChoice,
} from '@s4wave/web/object/ViewerBar.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import type { LevelActions } from '@s4wave/web/space/tree-levels.js'
import { cn } from '@s4wave/web/style/utils.js'
import { FactRow } from '@s4wave/web/ui/FactList.js'
import { useListState, type ListItem } from '@s4wave/web/ui/list/index.js'
import { Table, type TableColumn } from '@s4wave/web/ui/table/Table.js'
import type { TreeStateHandle } from '@s4wave/web/ui/tree/TreeState.js'

import { formatRelativeTime } from '../../git/util.js'
import { BrowseTree, type TypeIcon } from './BrowseTree.js'
import {
  browserHint,
  objectName,
  shownActions,
  type BrowserAction,
  type BrowserEvent,
  type BrowserNav,
  type BrowserScreen,
  type BrowserState,
  type Grouping,
  type NameType,
  type RelationGroup,
} from './object-browser.js'
import type { ObjectWrites } from './ObjectActionsMenu.js'
import { RelationGraph } from './RelationGraph.js'
import {
  relationLimit,
  type BrowserData,
  type ObjectDetail,
  type ObjectRow,
} from './useBrowserRead.js'

// searchDelay is how long typing rests before search reads.
const searchDelay = 200

// ObjectBrowserViewProps are the props of ObjectBrowserView.
export interface ObjectBrowserViewProps {
  state: BrowserState
  screen: BrowserScreen
  data: BrowserData | null
  error?: string
  nameType: NameType
  typeIcon: TypeIcon
  // trees are each grouping's expansion and selection, kept across views.
  trees: Record<Grouping, TreeStateHandle>
  levelActions: LevelActions
  writes: ObjectWrites
  onEvent: (event: BrowserEvent) => void
  onRetry: () => void
  // onAdd opens the Space's object wizard.
  onAdd: () => void
  className?: string
}

/**
 * ObjectBrowserView draws one state of ObjectBrowser.tla in a viewer pane: a
 * bar naming the view with its presses, the search field on the tree and
 * search views, and the body. A press appears only where the spec shows it,
 * and the spec's hint says what the body waits for or why it is empty.
 */
export function ObjectBrowserView({
  state,
  screen,
  data,
  error,
  nameType,
  typeIcon,
  trees,
  levelActions,
  writes,
  onEvent,
  onRetry,
  onAdd,
  className,
}: ObjectBrowserViewProps) {
  const shown = shownActions(screen)
  const { nav } = state

  return (
    <section
      aria-label="Objects"
      className={cn(
        'viewer-pane flex min-h-0 w-full min-w-0 flex-1 flex-col',
        className,
      )}
    >
      <BrowserBar
        state={state}
        screen={screen}
        data={data}
        shown={shown}
        nameType={nameType}
        onEvent={onEvent}
        onOpen={writes.openViewer}
        onAdd={onAdd}
      />
      {nav.view !== 'object' ? (
        <BrowserSearch
          query={nav.view === 'search' ? nav.query : ''}
          enabled={shown.has('search')}
          onSearch={(query) => onEvent({ type: 'search', query })}
        />
      ) : null}
      {screen.conn === 'down' && screen.load !== 'failed' ? (
        <p
          role="status"
          className="viewer-inset-x text-foreground-alt border-foreground/8 h-viewer-row flex shrink-0 items-center gap-2 border-b text-xs"
        >
          <LuWifiOff aria-hidden className="size-3.5 shrink-0" />
          {browserHint({ ...screen, load: 'ready' })}
        </p>
      ) : null}
      <BrowserBody
        state={state}
        screen={screen}
        data={data}
        error={error}
        shown={shown}
        nameType={nameType}
        typeIcon={typeIcon}
        trees={trees}
        levelActions={levelActions}
        writes={writes}
        onEvent={onEvent}
        onRetry={onRetry}
      />
    </section>
  )
}

// BrowserBar is the view's bar: Back off the tree, the view's name and a
// muted line of what it holds, the view's choice and its presses.
function BrowserBar({
  state,
  screen,
  data,
  shown,
  nameType,
  onEvent,
  onOpen,
  onAdd,
}: {
  state: BrowserState
  screen: BrowserScreen
  data: BrowserData | null
  shown: ReadonlySet<BrowserAction>
  nameType: NameType
  onEvent: (event: BrowserEvent) => void
  onOpen: (objectKey: string) => void
  onAdd: () => void
}) {
  const object = data?.view === 'object' ? data.object : null
  const { title, description } = barText(state, screen, data, nameType)

  const actions: ViewerBarAction[] = []
  if (shown.has('add')) {
    actions.push({
      id: 'add',
      label: 'Add object',
      icon: <LuPlus />,
      variant: 'primary',
      onClick: onAdd,
    })
  }
  if (object && shown.has('open')) {
    actions.push({
      id: 'open',
      label: 'Open',
      icon: <LuExternalLink />,
      variant: 'primary',
      onClick: () => onOpen(object.objectKey),
    })
  }

  return (
    <div className="border-foreground/8 flex shrink-0 items-center border-b">
      {shown.has('back') ? (
        <button
          type="button"
          aria-label="Back"
          title="Back"
          onClick={() => onEvent({ type: 'back' })}
          className="focus-ring h-viewer-press w-viewer-press text-foreground-alt hover:bg-foreground/8 hover:text-foreground ms-1 inline-flex shrink-0 items-center justify-center rounded transition-colors pointer-coarse:min-h-11 pointer-coarse:min-w-11 [&_svg]:size-3.5"
        >
          <LuArrowLeft aria-hidden />
        </button>
      ) : null}
      <ViewerBar
        className={cn('min-w-0 flex-1 border-b-0', shown.has('back') && 'ps-1')}
        title={title}
        description={description}
        actions={actions}
        choice={barChoice(state, shown, onEvent)}
        details={
          object && shown.has('copyKey')
            ? {
                label: 'Object',
                facts: <ObjectFacts object={object} nameType={nameType} />,
              }
            : undefined
        }
      />
    </div>
  )
}

// barChoice is the bar's one choice: the tree's grouping on the tree, and the
// relations view on an object. The two never show together.
function barChoice(
  state: BrowserState,
  shown: ReadonlySet<BrowserAction>,
  onEvent: (event: BrowserEvent) => void,
): ViewerBarChoice | undefined {
  if (shown.has('group')) {
    return {
      label: 'Group by',
      options: [
        { id: 'types', label: 'Type' },
        { id: 'keys', label: 'Key' },
      ],
      value: state.grouping,
      onChange: (id) => {
        if (id !== state.grouping) {
          onEvent({ type: 'group', grouping: id as Grouping })
        }
      },
    }
  }
  if (shown.has('toggleRelations')) {
    return {
      label: 'Relations',
      options: [
        { id: 'graph', label: 'Graph' },
        { id: 'list', label: 'List' },
      ],
      value: state.rel,
      onChange: (id) => {
        if (id !== state.rel) onEvent({ type: 'toggleRelations' })
      },
    }
  }
  return undefined
}

// barText names the view and says what it holds once read.
function barText(
  state: BrowserState,
  screen: BrowserScreen,
  data: BrowserData | null,
  nameType: NameType,
): { title: string; description?: string } {
  const { nav } = state
  switch (nav.view) {
    case 'tree':
      return {
        title: 'Objects',
        description:
          data?.view === 'tree' && screen.count > 0
            ? countOf(screen.count, 'object') +
              (data.tree.grouping === 'types'
                ? ' in ' + countOf(data.tree.types.length, 'type')
                : '')
            : undefined,
      }
    case 'search':
      return {
        title: 'Search',
        description:
          data?.view === 'search'
            ? countOf(
                data.groups.reduce((n, g) => n + g.rows.length, 0),
                'match',
              ) + (data.groups.length ? '' : ' for "' + nav.query.trim() + '"')
            : undefined,
      }
    case 'object': {
      const object = data?.view === 'object' ? data.object : null
      if (!object) return { title: 'Object' }
      return {
        title: objectName(object),
        description: [nameType(object.typeId), object.state, age(object.time)]
          .filter(Boolean)
          .join(' · '),
      }
    }
  }
}

// countOf writes a count with its noun, such as "29,240 objects".
function countOf(n: number, noun: string): string {
  const plural = noun.endsWith('ch') ? noun + 'es' : noun + 's'
  return n.toLocaleString() + ' ' + (n === 1 ? noun : plural)
}

// age is how long ago a declared time was, such as "2h ago", or empty.
function age(time?: Date): string {
  return time
    ? formatRelativeTime(BigInt(Math.floor(time.getTime() / 1000)))
    : ''
}

// ObjectFacts are the open object's facts in the bar's Details: its type,
// declared state and time, and its key to copy.
function ObjectFacts({
  object,
  nameType,
}: {
  object: ObjectDetail
  nameType: NameType
}) {
  return (
    <>
      <FactRow
        label="Type"
        value={nameType(object.typeId)}
        kind="text"
        control={null}
      />
      {object.state ? (
        <FactRow
          label="State"
          value={object.state}
          kind="text"
          control={null}
        />
      ) : null}
      {object.time ? (
        <FactRow
          label="Updated"
          value={age(object.time)}
          kind="text"
          control={null}
        />
      ) : null}
      <FactRow label="Key" value={object.objectKey} />
    </>
  )
}

// BrowserSearch is the search field. Typing rests briefly before it searches;
// clearing it returns to the tree. A query changed from outside, as by Back,
// replaces the draft. It locks only offline, never while results load.
function BrowserSearch({
  query,
  enabled,
  onSearch,
}: {
  query: string
  enabled: boolean
  onSearch: (query: string) => void
}) {
  const [draft, setDraft] = useState(query)
  const [synced, setSynced] = useState(query)
  if (synced !== query) {
    setSynced(query)
    setDraft(query)
  }
  const id = useId()
  const search = useEffectEvent((next: string) => onSearch(next))
  useEffect(() => {
    if (draft === query) return
    const timer = setTimeout(() => search(draft), searchDelay)
    return () => clearTimeout(timer)
  }, [draft, query])

  return (
    <div className="viewer-inset-x shrink-0 py-1.5">
      <div className="border-foreground/10 bg-background-card/40 focus-within:border-brand/50 max-w-viewer-table flex h-7 items-center gap-2 rounded-md border px-2 pointer-coarse:h-11">
        <LuSearch
          aria-hidden
          className="text-foreground-alt size-3.5 shrink-0"
        />
        <label htmlFor={id} className="sr-only">
          Search objects
        </label>
        <input
          id={id}
          type="search"
          value={draft}
          disabled={!enabled}
          placeholder="Search titles and keys"
          onChange={(e) => setDraft(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Escape' && draft) {
              e.preventDefault()
              setDraft('')
            }
          }}
          className="text-foreground placeholder:text-foreground-alt/70 h-full min-w-0 flex-1 bg-transparent text-xs outline-none disabled:opacity-50"
        />
      </div>
    </div>
  )
}

// BrowserBody draws the view's read: waiting, failed with its next step, or
// the read's tree, matches or object.
function BrowserBody({
  state,
  screen,
  data,
  error,
  shown,
  nameType,
  typeIcon,
  trees,
  levelActions,
  writes,
  onEvent,
  onRetry,
}: {
  state: BrowserState
  screen: BrowserScreen
  data: BrowserData | null
  error?: string
  shown: ReadonlySet<BrowserAction>
  nameType: NameType
  typeIcon: TypeIcon
  trees: Record<Grouping, TreeStateHandle>
  levelActions: LevelActions
  writes: ObjectWrites
  onEvent: (event: BrowserEvent) => void
  onRetry: () => void
}) {
  // A read that is not ready says what it waits for or why it failed.
  if (screen.load === 'loading') {
    return <ViewerStatus state="waiting" what={waitingFor(state.nav)} />
  }
  if (screen.load === 'failed' || !data) {
    return (
      <ViewerStatus
        state="failed"
        message={
          screen.conn === 'down'
            ? browserHint(screen)
            : browserHint(screen) + (error ? ': ' + error : '')
        }
        retry={shown.has('retry') ? onRetry : undefined}
      />
    )
  }

  return (
    <ReadyBody
      state={state}
      screen={screen}
      data={data}
      shown={shown}
      nameType={nameType}
      typeIcon={typeIcon}
      trees={trees}
      levelActions={levelActions}
      writes={writes}
      onEvent={onEvent}
    />
  )
}

// ReadyBody draws a ready read: the tree, the matches, or the open object's
// relations.
function ReadyBody({
  state,
  screen,
  data,
  shown,
  nameType,
  typeIcon,
  trees,
  levelActions,
  writes,
  onEvent,
}: {
  state: BrowserState
  screen: BrowserScreen
  data: BrowserData
  shown: ReadonlySet<BrowserAction>
  nameType: NameType
  typeIcon: TypeIcon
  trees: Record<Grouping, TreeStateHandle>
  levelActions: LevelActions
  writes: ObjectWrites
  onEvent: (event: BrowserEvent) => void
}) {
  const openObject = shown.has('openObject')
    ? (objectKey: string) => onEvent({ type: 'openObject', objectKey })
    : undefined
  switch (data.view) {
    case 'tree':
      if (!screen.count) {
        return <ViewerStatus state="empty" message={browserHint(screen)} />
      }
      return (
        <div className="flex min-h-0 flex-1 flex-col">
          <BrowseTree
            key={data.tree.grouping}
            tree={data.tree}
            state={trees[data.tree.grouping]}
            levelActions={levelActions}
            nameType={nameType}
            typeIcon={typeIcon}
            onOpenObject={openObject}
            writes={shown.has('rowActions') ? writes : undefined}
          />
        </div>
      )
    case 'search':
      return (
        <ObjectTable
          key={state.nav.view === 'search' ? state.nav.query : ''}
          rows={data.groups.flatMap((g) => g.rows)}
          nameType={nameType}
          empty="No matches"
          onOpen={openObject}
        />
      )
    case 'object':
      return data.object ? (
        <ObjectRelations
          object={data.object}
          rel={state.rel}
          shown={shown}
          nameType={nameType}
          onEvent={onEvent}
        />
      ) : (
        <ViewerStatus state="empty" message={browserHint(screen)} />
      )
  }
}

// waitingFor names what a view waits for.
function waitingFor(nav: BrowserNav): string {
  switch (nav.view) {
    case 'tree':
      return 'objects'
    case 'search':
      return 'matches'
    case 'object':
      return 'relations'
  }
}

// tableClass sizes a Table to the body: the rest of the pane's height, and at
// most viewer-table wide so the eye can follow a row.
const tableClass = 'max-w-viewer-table min-h-0 w-full flex-1'

// ObjectLine is one row of an object table.
interface ObjectLine {
  objectKey: string
  name: string
  type: string
  state: string
}

// objectColumns are the matches' columns: the name, then by width the type,
// the declared state and the key.
const objectColumns: readonly TableColumn<ObjectLine>[] = [
  { key: 'name', label: 'Name', text: (row) => row.name },
  { key: 'type', label: 'Type', minWidth: 8, text: (row) => row.type },
  { key: 'state', label: 'State', minWidth: 6, text: (row) => row.state },
  {
    key: 'key',
    label: 'Key',
    kind: 'id',
    minWidth: 14,
    text: (row) => row.objectKey,
  },
]

// ObjectTable lists search matches by name, opening one on Enter or a double
// click.
function ObjectTable({
  rows,
  nameType,
  empty,
  onOpen,
}: {
  rows: readonly ObjectRow[]
  nameType: NameType
  empty: string
  onOpen?: (objectKey: string) => void
}) {
  const listState = useListState(null, 'object-browser-objects')
  const items = useMemo(
    (): ListItem<ObjectLine>[] =>
      rows.map((row) => ({
        id: row.objectKey,
        data: {
          objectKey: row.objectKey,
          name: objectName(row),
          type: nameType(row.typeId),
          state: row.state,
        },
      })),
    [rows, nameType],
  )
  return (
    <Table
      rows={items}
      columns={objectColumns}
      state={listState}
      label="Matches"
      className={tableClass}
      placeholder={<ViewerStatus state="empty" message={empty} />}
      onOpen={(open) => {
        const objectKey = open[0]?.data?.objectKey
        if (objectKey) onOpen?.(objectKey)
      }}
    />
  )
}

// ObjectRelations draws the open object's relations as the graph or the
// list the person chose, or says it has none.
function ObjectRelations({
  object,
  rel,
  shown,
  nameType,
  onEvent,
}: {
  object: ObjectDetail
  rel: BrowserState['rel']
  shown: ReadonlySet<BrowserAction>
  nameType: NameType
  onEvent: (event: BrowserEvent) => void
}) {
  const follow = shown.has('follow')
    ? (objectKey: string) => onEvent({ type: 'openObject', objectKey })
    : undefined
  if (!object.groups.length) {
    return <ViewerStatus state="empty" message="No relations" />
  }

  const truncated = object.truncated ? (
    <p className="viewer-inset-x text-foreground-alt shrink-0 py-1 text-xs">
      Showing the first {relationLimit} relations each way
    </p>
  ) : null
  if (rel === 'list') {
    return (
      <div className="flex min-h-0 flex-1 flex-col">
        <RelationTable
          groups={object.groups}
          nameType={nameType}
          follow={follow}
        />
        {truncated}
      </div>
    )
  }
  return (
    <div className="viewer-inset min-h-0 flex-1 overflow-auto">
      <RelationGraph
        object={object}
        groups={object.groups}
        nameType={nameType}
        follow={follow}
        toList={() => onEvent({ type: 'toggleRelations' })}
      />
      {truncated}
    </div>
  )
}

// RelationLine is one related object of the relations table.
interface RelationLine {
  objectKey: string
  name: string
  relation: string
  direction: 'out' | 'in'
  type: string
  state: string
}

// relationColumns are the relations table's columns: the related object,
// the relation with its direction, the object's type and its state.
const relationColumns: readonly TableColumn<RelationLine>[] = [
  { key: 'name', label: 'Name', text: (row) => row.name },
  {
    key: 'relation',
    label: 'Relation',
    minWidth: 8,
    priority: 1,
    text: (row) =>
      row.relation + (row.direction === 'out' ? ', outgoing' : ', incoming'),
    cell: (row) => {
      const Arrow = row.direction === 'out' ? LuArrowUpRight : LuArrowDownLeft
      return (
        <span className="flex min-w-0 items-center gap-1">
          <Arrow
            aria-label={row.direction === 'out' ? 'outgoing' : 'incoming'}
            className="size-3 shrink-0"
          />
          <span className="truncate">{row.relation}</span>
        </span>
      )
    },
    compare: (a, b) =>
      a.direction.localeCompare(b.direction) * -1 ||
      a.relation.localeCompare(b.relation),
  },
  {
    key: 'type',
    label: 'Type',
    minWidth: 8,
    priority: 2,
    text: (row) => row.type,
  },
  {
    key: 'state',
    label: 'State',
    minWidth: 6,
    priority: 3,
    text: (row) => row.state,
  },
]

// RelationTable lists every related object, outgoing first and each
// direction by relation, following one on Enter or a double click.
function RelationTable({
  groups,
  nameType,
  follow,
}: {
  groups: readonly RelationGroup[]
  nameType: NameType
  follow?: (objectKey: string) => void
}) {
  const listState = useListState(null, 'object-browser-relations')
  const rows = useMemo(
    (): ListItem<RelationLine>[] =>
      groups.flatMap((g) =>
        g.members.map((m) => ({
          id: g.id + ' ' + m.objectKey,
          data: {
            objectKey: m.objectKey,
            name: objectName(m),
            relation: g.label,
            direction: g.direction,
            type: nameType(m.typeId),
            state: m.state,
          },
        })),
      ),
    [groups, nameType],
  )
  return (
    <Table
      rows={rows}
      columns={relationColumns}
      state={listState}
      label="Relations"
      className={tableClass}
      onOpen={(open) => {
        const objectKey = open[0]?.data?.objectKey
        if (objectKey) follow?.(objectKey)
      }}
    />
  )
}
