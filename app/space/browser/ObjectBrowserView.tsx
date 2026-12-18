import { useEffect, useEffectEvent, useId, useMemo, useState } from 'react'
import { LuArrowLeft, LuPlus, LuSearch, LuWifiOff } from 'react-icons/lu'

import {
  ViewerBar,
  type ViewerBarAction,
  type ViewerBarChoice,
} from '@s4wave/web/object/ViewerBar.js'
import {
  objectName,
  type NameType,
} from '@s4wave/web/object/relations/relations.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import type { LevelActions } from '@s4wave/web/space/tree-levels.js'
import { cn } from '@s4wave/web/style/utils.js'
import { useListState, type ListItem } from '@s4wave/web/ui/list/index.js'
import { Table, type TableColumn } from '@s4wave/web/ui/table/Table.js'
import type { TreeStateHandle } from '@s4wave/web/ui/tree/TreeState.js'

import { BrowseTree, type TypeIcon } from './BrowseTree.js'
import {
  browserHint,
  shownActions,
  type BrowserAction,
  type BrowserEvent,
  type BrowserNav,
  type BrowserScreen,
  type BrowserState,
  type Grouping,
} from './object-browser.js'
import { ObjectActionsMenu, type ObjectWrites } from './ObjectActionsMenu.js'
import { useObjectActionsMenu } from './object-actions-menu-state.js'
import type { BrowserData, ObjectRow } from './useBrowserRead.js'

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
  // openKey is the object the Space's viewer shows, marked in the tree.
  openKey?: string
  onEvent: (event: BrowserEvent) => void
  onRetry: () => void
  // onAdd opens the Space's object wizard.
  onAdd: () => void
  className?: string
}

/**
 * ObjectBrowserView draws one state of ObjectBrowser.tla in a viewer pane: a
 * bar naming the view with its presses, the search field, and the body.
 * Enter or a double click on an object opens it in its viewer. A press appears only where the spec shows it,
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
  openKey,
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
        onEvent={onEvent}
        onAdd={onAdd}
      />
      <BrowserSearch
        query={nav.view === 'search' ? nav.query : ''}
        enabled={shown.has('search')}
        onSearch={(query) => onEvent({ type: 'search', query })}
      />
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
        openKey={openKey}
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
  onEvent,
  onAdd,
}: {
  state: BrowserState
  screen: BrowserScreen
  data: BrowserData | null
  shown: ReadonlySet<BrowserAction>
  onEvent: (event: BrowserEvent) => void
  onAdd: () => void
}) {
  const { title, description } = barText(state, screen, data)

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

  return (
    <div className="flex shrink-0 items-center">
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
      />
    </div>
  )
}

// barChoice is the bar's one choice: the tree's grouping on the tree.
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
  return undefined
}

// barText names the view and says what it holds once read.
function barText(
  state: BrowserState,
  screen: BrowserScreen,
  data: BrowserData | null,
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
  }
}

// countOf writes a count with its noun, such as "29,240 objects".
function countOf(n: number, noun: string): string {
  const plural = noun.endsWith('ch') ? noun + 'es' : noun + 's'
  return n.toLocaleString() + ' ' + (n === 1 ? noun : plural)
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
      <div className="border-foreground/10 bg-background-card/40 focus-within:border-brand/50 flex h-7 w-full items-center gap-2 rounded-md border px-2 pointer-coarse:h-11">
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
// the read's tree or matches.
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
  openKey,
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
  openKey?: string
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
      openKey={openKey}
    />
  )
}

// ReadyBody draws a ready read: the tree or the matches. An object row opens
// the object in its viewer.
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
  openKey,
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
  openKey?: string
}) {
  const openObject = shown.has('openObject') ? writes.openViewer : undefined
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
            openKey={openKey}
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
          writes={shown.has('rowActions') ? writes : undefined}
        />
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
  }
}

// tableClass sizes a Table to fill the body's full width and remaining height.
const tableClass = 'min-h-0 w-full flex-1'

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
// click. With writes, a right click opens the row's actions menu, the same
// menu as a tree row's.
function ObjectTable({
  rows,
  nameType,
  empty,
  onOpen,
  writes,
}: {
  rows: readonly ObjectRow[]
  nameType: NameType
  empty: string
  onOpen?: (objectKey: string) => void
  writes?: ObjectWrites
}) {
  const listState = useListState(null, 'object-browser-objects')
  const menu = useObjectActionsMenu()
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
    <>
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
        onRowContextMenu={
          writes
            ? (row, e) => {
                const objectKey = row.data?.objectKey
                if (!objectKey) return
                menu.open(objectKey, e.clientX, e.clientY)
              }
            : undefined
        }
      />
      {writes ? (
        <ObjectActionsMenu
          state={menu.state}
          dispatch={menu.dispatch}
          writes={writes}
        />
      ) : null}
    </>
  )
}
