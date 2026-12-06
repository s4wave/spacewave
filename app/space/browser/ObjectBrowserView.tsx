import {
  useEffect,
  useEffectEvent,
  useId,
  useMemo,
  useState,
  type ReactNode,
} from 'react'
import {
  LuArrowDownLeft,
  LuArrowLeft,
  LuArrowUpRight,
  LuExternalLink,
  LuFolderTree,
  LuPlus,
  LuSearch,
  LuWifiOff,
} from 'react-icons/lu'

import {
  ViewerBar,
  type ViewerBarAction,
} from '@s4wave/web/object/ViewerBar.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { cn } from '@s4wave/web/style/utils.js'
import { FactRow } from '@s4wave/web/ui/FactList.js'
import { useListState, type ListItem } from '@s4wave/web/ui/list/index.js'
import { Table, type TableColumn } from '@s4wave/web/ui/table/Table.js'

import { formatRelativeTime } from '../../git/util.js'
import {
  browserHint,
  objectName,
  shownActions,
  type BrowserAction,
  type BrowserEvent,
  type BrowserNav,
  type BrowserScreen,
  type BrowserState,
  type NameType,
  type RelationGroup,
} from './object-browser.js'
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
  onEvent: (event: BrowserEvent) => void
  onRetry: () => void
  // onOpen opens an object in its viewer.
  onOpen: (objectKey: string) => void
  // onMore reads the next page of a type's objects.
  onMore: () => void
  // onAdd opens the Space's object wizard.
  onAdd: () => void
  // keys is the key tree the expert view shows.
  keys?: ReactNode
  className?: string
}

/**
 * ObjectBrowserView draws one state of ObjectBrowser.tla in a viewer pane: a
 * bar naming the view with its presses, the search field on the types and
 * search views, and the body. A press appears only where the spec shows it,
 * and the spec's hint says what the body waits for or why it is empty.
 * Lists are Tables, so they sort, shed columns by width and open on Enter or
 * a double click like every list in Spacewave.
 */
export function ObjectBrowserView({
  state,
  screen,
  data,
  error,
  nameType,
  onEvent,
  onRetry,
  onOpen,
  onMore,
  onAdd,
  keys,
  className,
}: ObjectBrowserViewProps) {
  const shown = shownActions(screen)
  const { nav } = state
  const searching = nav.view === 'types' || nav.view === 'search'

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
        onOpen={onOpen}
        onAdd={onAdd}
      />
      {searching ? (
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
        onEvent={onEvent}
        onRetry={onRetry}
        onMore={onMore}
        keys={keys}
      />
    </section>
  )
}

// BrowserBar is the view's bar: Back off the types, the view's name and a
// muted line of what it holds, and the view's presses.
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
  const { nav, rel } = state
  const object = data?.view === 'object' ? data.object : null

  // Name the view and say what it holds.
  const { title, description } = barText(nav, screen, data, nameType)

  // Gather the view's presses.
  const actions: ViewerBarAction[] = []
  if (shown.has('openKeys')) {
    actions.push({
      id: 'keys',
      label: 'Key tree',
      icon: <LuFolderTree />,
      onClick: () => onEvent({ type: 'openKeys' }),
    })
  }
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
        choice={
          shown.has('toggleRelations')
            ? {
                label: 'Relations',
                options: [
                  { id: 'graph', label: 'Graph' },
                  { id: 'list', label: 'List' },
                ],
                value: rel,
                onChange: (id) => {
                  if (id !== rel) onEvent({ type: 'toggleRelations' })
                },
              }
            : undefined
        }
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

// barText names the view and says what it holds once read.
function barText(
  nav: BrowserNav,
  screen: BrowserScreen,
  data: BrowserData | null,
  nameType: NameType,
): { title: string; description?: string } {
  switch (nav.view) {
    case 'types':
      return {
        title: 'Objects',
        description:
          data?.view === 'types' && screen.count > 0
            ? countOf(screen.count, 'object') +
              ' in ' +
              countOf(data.types.length, 'type')
            : undefined,
      }
    case 'objects':
      return {
        title: nameType(nav.typeId, true),
        description:
          data?.view === 'objects' ? countOf(data.count, 'object') : undefined,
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
    case 'keys':
      return { title: 'Key tree' }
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
// clearing it returns to the types. A query changed from outside, as by Back,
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
          className="text-foreground placeholder:text-foreground-alt/70 h-full min-w-0 flex-1 bg-transparent text-xs outline-none disabled:opacity-50"
        />
      </div>
    </div>
  )
}

// BrowserBody draws the view's read: waiting, failed with its next step, or
// the read's list, key tree or object.
function BrowserBody({
  state,
  screen,
  data,
  error,
  shown,
  nameType,
  onEvent,
  onRetry,
  onMore,
  keys,
}: {
  state: BrowserState
  screen: BrowserScreen
  data: BrowserData | null
  error?: string
  shown: ReadonlySet<BrowserAction>
  nameType: NameType
  onEvent: (event: BrowserEvent) => void
  onRetry: () => void
  onMore: () => void
  keys?: ReactNode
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
      onEvent={onEvent}
      onMore={onMore}
      keys={keys}
    />
  )
}

// ReadyBody draws a ready read: the types, a list of objects, the key tree,
// or the open object's relations.
function ReadyBody({
  state,
  screen,
  data,
  shown,
  nameType,
  onEvent,
  onMore,
  keys,
}: {
  state: BrowserState
  screen: BrowserScreen
  data: BrowserData
  shown: ReadonlySet<BrowserAction>
  nameType: NameType
  onEvent: (event: BrowserEvent) => void
  onMore: () => void
  keys?: ReactNode
}) {
  const openType = shown.has('openType')
    ? (typeId: string) => onEvent({ type: 'openType', typeId })
    : undefined
  const openObject = shown.has('openObject')
    ? (objectKey: string) => onEvent({ type: 'openObject', objectKey })
    : undefined
  switch (data.view) {
    case 'types':
      return data.types.length ? (
        <TypeTable types={data.types} nameType={nameType} onOpen={openType} />
      ) : (
        <ViewerStatus state="empty" message={browserHint(screen)} />
      )
    case 'objects':
      return (
        <ObjectTable
          key={state.nav.view === 'objects' ? state.nav.typeId : ''}
          rows={data.rows}
          nameType={nameType}
          withType={false}
          empty="No objects of this type"
          onOpen={openObject}
          more={data.more ? onMore : undefined}
        />
      )
    case 'search':
      return (
        <ObjectTable
          key={state.nav.view === 'search' ? state.nav.query : ''}
          rows={data.groups.flatMap((g) => g.rows)}
          nameType={nameType}
          withType={true}
          empty="No matches"
          onOpen={openObject}
        />
      )
    case 'keys':
      return <div className="flex min-h-0 flex-1 flex-col">{keys}</div>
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
    case 'types':
    case 'keys':
      return 'types'
    case 'objects':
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

// TypeLine is one row of the types table.
interface TypeLine {
  typeId: string
  name: string
  count: number
}

// typeColumns are the types table's columns: each type and its count.
const typeColumns: readonly TableColumn<TypeLine>[] = [
  { key: 'type', label: 'Type', text: (row) => row.name },
  {
    key: 'count',
    label: 'Objects',
    minWidth: 5,
    end: true,
    text: (row) => row.count.toLocaleString(),
    compare: (a, b) => a.count - b.count,
  },
]

// TypeTable lists the Space's types by name with their counts.
function TypeTable({
  types,
  nameType,
  onOpen,
}: {
  types: readonly { typeId: string; count: number }[]
  nameType: NameType
  onOpen?: (typeId: string) => void
}) {
  const listState = useListState(null, 'object-browser-types')
  const rows = useMemo(
    () =>
      types
        .map((t) => ({
          id: t.typeId,
          data: {
            typeId: t.typeId,
            name: nameType(t.typeId, t.count !== 1),
            count: t.count,
          },
        }))
        .toSorted((a, b) => a.data.name.localeCompare(b.data.name)),
    [types, nameType],
  )
  return (
    <Table
      rows={rows}
      columns={typeColumns}
      state={listState}
      label="Types"
      className={tableClass}
      onOpen={(open) => {
        const typeId = open[0]?.data?.typeId
        if (typeId) onOpen?.(typeId)
      }}
    />
  )
}

// ObjectLine is one row of an object table.
interface ObjectLine {
  objectKey: string
  name: string
  type: string
  state: string
}

// objectColumns are an object table's columns: the name, then by width the
// type when the rows mix types, the declared state and the key.
function objectColumns(withType: boolean): readonly TableColumn<ObjectLine>[] {
  return [
    { key: 'name', label: 'Name', text: (row) => row.name },
    ...(withType
      ? [
          {
            key: 'type',
            label: 'Type',
            minWidth: 8,
            text: (row: ObjectLine) => row.type,
          },
        ]
      : []),
    { key: 'state', label: 'State', minWidth: 6, text: (row) => row.state },
    {
      key: 'key',
      label: 'Key',
      kind: 'id',
      minWidth: 14,
      text: (row) => row.objectKey,
    },
  ]
}

// ObjectTable lists objects by name, opening one on Enter or a double click.
// more adds a press under the rows that reads the next page.
function ObjectTable({
  rows,
  nameType,
  withType,
  empty,
  onOpen,
  more,
}: {
  rows: readonly ObjectRow[]
  nameType: NameType
  withType: boolean
  empty: string
  onOpen?: (objectKey: string) => void
  more?: () => void
}) {
  const listState = useListState(null, 'object-browser-objects')
  const columns = useMemo(() => objectColumns(withType), [withType])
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
    <div className="flex min-h-0 flex-1 flex-col">
      <Table
        rows={items}
        columns={columns}
        state={listState}
        label="Objects"
        className={tableClass}
        placeholder={<ViewerStatus state="empty" message={empty} />}
        onOpen={(open) => {
          const objectKey = open[0]?.data?.objectKey
          if (objectKey) onOpen?.(objectKey)
        }}
      />
      {more ? (
        // 6px here plus the press's 8px puts its text on the Table's 14px
        // column edge.
        <div className="border-foreground/8 shrink-0 border-t px-1.5 py-1">
          <button
            type="button"
            onClick={more}
            className="focus-ring h-viewer-press text-foreground-alt hover:bg-foreground/8 hover:text-foreground rounded px-2 text-xs transition-colors pointer-coarse:min-h-11"
          >
            Show more
          </button>
        </div>
      ) : null}
    </div>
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
