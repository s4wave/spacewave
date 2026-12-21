import { useMemo, useState } from 'react'
import { LuChevronRight } from 'react-icons/lu'

import type {
  DomainCatalog,
  DomainResolution,
  KconfigDomain,
  KconfigEdit,
  MenuNode,
  SymbolEntry,
} from '@go/github.com/s4wave/spacewave/os/kconfig/kconfig.pb.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.component.js'
import { SearchBox } from '@s4wave/web/ui/SearchBox.js'
import { SegmentedControl } from '@s4wave/web/ui/SegmentedControl.js'
import { cn } from '@s4wave/web/style/utils.js'

import {
  domainLabel,
  domainPrefix,
  editFor,
  effectiveChange,
  indexSymbols,
  isLinuxPreview,
  pinLabel,
  searchSymbols,
  shownValue,
  type KconfigSymbols,
} from './kconfig-symbols.js'
import { KconfigSymbolDetail } from './KconfigSymbolDetail.js'
import { KconfigValueControl } from './KconfigValueControl.js'

/**
 * KconfigCatalogState is the load of one domain's catalog for the pinned
 * source: waiting, failed with a retry when reading again can succeed, or
 * loaded.
 */
export type KconfigCatalogState =
  | { state: 'loading' }
  | { state: 'failed'; message: string; retry?: () => void }
  | { state: 'loaded'; catalog: DomainCatalog }

/** KconfigEditorProps edits one Kconfig domain of an OS Config draft. */
export interface KconfigEditorProps {
  domain: KconfigDomain
  catalog: KconfigCatalogState
  // resolution is the Worker's latest answer for this domain, if any.
  resolution?: DomainResolution
  // resolutionStale marks a resolution of an older draft revision; its
  // values are shown dimmed as the last known result.
  resolutionStale: boolean
  // edits are the draft's pending edits in this domain.
  edits: readonly KconfigEdit[]
  // editable is false while the draft takes no edits, such as during a save
  // or for a reader.
  editable: boolean
  // onEdit sends one change of one or more symbols to the draft.
  onEdit: (edits: KconfigEdit[]) => void
  // reveal opens one option, searched by its name, each time seq changes,
  // such as from a link in the resolution or a diagnostic.
  reveal?: { name: string; seq: number }
}

type Filter = 'all' | 'changed'

// searchLimit caps the rows one search draws; a longer list asks for more words.
const searchLimit = 100

/**
 * KconfigEditor finds and sets the options of one Kconfig domain, Linux or
 * Buildroot, against the catalog of the pinned source. A person searches by
 * name or prompt, browses the menu tree, or lists what changed, and opens an
 * option to see its dependencies and which layer set it. Every value comes
 * from the catalog or the Worker's resolution; an edit records only the
 * request, which the Worker resolves before Save.
 */
export function KconfigEditor(props: KconfigEditorProps) {
  const { catalog, domain } = props
  const label = domainLabel(domain)
  if (catalog.state === 'loading') {
    return (
      <ViewerStatus state="waiting" what={`the ${label} catalog`} rows={6} />
    )
  }
  if (catalog.state === 'failed') {
    return (
      <ViewerStatus
        state="failed"
        message={`Could not load the ${label} catalog: ${catalog.message}`}
        retry={catalog.retry}
      />
    )
  }
  return <LoadedEditor {...props} catalog={catalog.catalog} />
}

// pinText names the source the catalog was read from.
function pinText(
  catalog: DomainCatalog,
  label: string,
  stale: boolean,
): string {
  const pin = catalog.sourcePin
  const what = pin?.revision
    ? `Pinned ${pinLabel(pin, label)}`
    : `${label} catalog`
  return stale ? `${what}, values from an earlier draft` : what
}

// searchNote counts a search's matches and says when the list is cut.
function searchNote(
  label: string,
  query: string,
  shown: number,
  total: number,
): string {
  if (total === 0) return `No ${label} option matches ${query.trim()}.`
  if (total > shown)
    return `Showing ${shown} of ${total} matches. Add words to narrow the search.`
  return `${total} ${total === 1 ? 'match' : 'matches'}`
}

// LoadedEditor is the editor once its catalog arrived: search, the filter,
// and the list it picks.
function LoadedEditor({
  domain,
  catalog,
  resolution,
  resolutionStale,
  edits,
  editable,
  onEdit,
  reveal,
}: Omit<KconfigEditorProps, 'catalog'> & { catalog: DomainCatalog }) {
  const [query, setQuery] = useState('')
  const [filter, setFilter] = useState<Filter>('all')
  const [selected, setSelected] = useState('')
  const label = domainLabel(domain)

  // Follow a new reveal request while rendering, so the option opens in the
  // same paint as the press that asked for it.
  const [revealed, setRevealed] = useState(0)
  if (reveal && reveal.seq !== revealed) {
    setRevealed(reveal.seq)
    setFilter('all')
    setQuery(reveal.name)
    setSelected(reveal.name)
  }

  // Index the catalog under the resolution's deltas once per change of either.
  const symbols = useMemo(
    () => indexSymbols(catalog, resolution),
    [catalog, resolution],
  )

  // List the changed symbols: the person's edits, then what the Worker
  // reports changed from the baseline. Imported requests that restate the
  // baseline are not changes.
  const changed = useMemo(() => {
    const names = new Set<string>()
    for (const e of edits) if (e.symbolName) names.add(e.symbolName)
    for (const s of resolution?.changedSymbols ?? [])
      if (s.name && effectiveChange(s)) names.add(s.name)
    return [...names].map((n) => symbols.get(n) ?? { name: n })
  }, [edits, resolution, symbols])

  // Run the search once per query or catalog change.
  const search = useMemo(
    () => searchSymbols(symbols, domain, query, searchLimit),
    [symbols, domain, query],
  )

  const rowProps: RowProps = {
    domain,
    symbols,
    edits,
    editable,
    onEdit,
    selected,
    onToggle: (name) => setSelected((cur) => (cur === name ? '' : name)),
    onOpen: (name) => {
      setFilter('all')
      setQuery(name)
      setSelected(name)
    },
  }

  return (
    <section
      aria-label={`${label} options`}
      className="flex min-w-0 flex-col gap-2"
    >
      <div className="flex flex-wrap items-center gap-2">
        <SearchBox
          label={`Search ${label} options`}
          value={query}
          onChange={setQuery}
          placeholder={`Search ${domainPrefix(domain)} options`}
          className="min-w-48 flex-1"
        />
        <SegmentedControl<Filter>
          label="Options shown"
          options={[
            { value: 'all', label: 'All options' },
            { value: 'changed', label: `Changed (${changed.length})` },
          ]}
          value={filter}
          onChange={setFilter}
          className="w-52"
        />
      </div>
      <p className="text-foreground-alt/70 truncate text-xs">
        {pinText(catalog, label, resolutionStale)}
      </p>
      {isLinuxPreview(catalog.sourcePin) && (
        <p className="text-warning max-w-prose text-xs">
          Preview: this Worker has no pinned board cross toolchain, so options
          that depend on the compiler can differ from the final build.
        </p>
      )}
      <EditorList
        filter={filter}
        query={query}
        changed={changed}
        search={search}
        menus={catalog.menus ?? []}
        label={label}
        rowProps={rowProps}
      />
    </section>
  )
}

// EditorList is the list the filter and query pick: what changed, the
// search's matches, or the menu tree.
function EditorList(p: {
  filter: Filter
  query: string
  changed: SymbolEntry[]
  search: { matches: SymbolEntry[]; total: number }
  menus: MenuNode[]
  label: string
  rowProps: RowProps
}) {
  if (p.filter === 'changed') {
    if (p.changed.length === 0) {
      return (
        <p className="text-foreground-alt/70 text-xs">
          No changes yet. Search for an option and pick a value.
        </p>
      )
    }
    return <SymbolRows entries={p.changed} {...p.rowProps} />
  }
  if (p.query.trim() === '') return <MenuTree menus={p.menus} {...p.rowProps} />
  return (
    <>
      <p role="status" className="text-foreground-alt/60 text-xs">
        {searchNote(p.label, p.query, p.search.matches.length, p.search.total)}
      </p>
      <SymbolRows entries={p.search.matches} {...p.rowProps} />
    </>
  )
}

// RowProps is what every symbol row needs from the editor.
interface RowProps {
  domain: KconfigDomain
  symbols: KconfigSymbols
  edits: readonly KconfigEdit[]
  editable: boolean
  onEdit: (edits: KconfigEdit[]) => void
  selected: string
  onToggle: (name: string) => void
  onOpen: (name: string) => void
}

// SymbolRows lists symbol rows on one grid.
function SymbolRows({
  entries,
  ...rest
}: RowProps & { entries: SymbolEntry[] }) {
  return (
    <ul className="flex flex-col">
      {entries.map((entry) => (
        <SymbolRow key={entry.name} entry={entry} {...rest} />
      ))}
    </ul>
  )
}

// symbolMark words a row's standing: the person's change, a value pulled in
// by another option, blocked, or replaced by a later layer.
function symbolMark(entry: SymbolEntry, edit: KconfigEdit | undefined) {
  if (edit)
    return {
      text: (edit.reset ?? false) ? 'reset' : 'your change',
      tone: 'text-brand',
    }
  if (entry.blocked ?? false) return { text: 'blocked', tone: 'text-warning' }
  if (entry.transitiveChange ?? false)
    return { text: 'pulled in', tone: 'text-foreground-alt/70' }
  if (entry.shadowed ?? false)
    return { text: 'layer override', tone: 'text-foreground-alt/70' }
  if (!(entry.visible ?? false))
    return { text: 'hidden', tone: 'text-foreground-alt/70' }
  return null
}

// SymbolRow is one option: its name and prompt, its standing and its value,
// opening to its detail.
function SymbolRow({
  entry,
  domain,
  edits,
  editable,
  onEdit,
  selected,
  onToggle,
  onOpen,
}: RowProps & { entry: SymbolEntry }) {
  const name = entry.name ?? ''
  const edit = editFor(edits, name)
  const open = selected === name
  const mark = symbolMark(entry, edit)
  const value = shownValue(entry, edit)
  const settable =
    editable && (entry.changeable ?? false) && entry.type !== undefined
  const detailId = `kconfig-${domain}-${name}`

  return (
    <li className="border-foreground/6 border-b last:border-b-0">
      <div className="min-h-viewer-row grid-cols-kconfig-row grid items-center gap-2">
        <button
          type="button"
          aria-expanded={open}
          aria-controls={detailId}
          onClick={() => onToggle(name)}
          className="focus-ring hover:bg-foreground/5 min-h-viewer-row flex min-w-0 items-center gap-2 self-stretch rounded px-1 text-left"
        >
          <span className="text-foreground shrink-0 font-mono text-xs">
            {name}
          </span>
          <span className="text-foreground-alt/60 min-w-0 truncate text-xs">
            {entry.prompt}
          </span>
          {mark && (
            <span className={cn('ml-auto shrink-0 text-xs', mark.tone)}>
              {mark.text}
            </span>
          )}
        </button>
        {settable ? (
          <KconfigValueControl
            entry={entry}
            value={value}
            disabled={false}
            onChange={(v) => onEdit([{ domain, symbolName: name, value: v }])}
          />
        ) : (
          <span className="text-foreground-alt/70 truncate px-1 text-right font-mono text-xs tabular-nums">
            {value || 'unset'}
          </span>
        )}
      </div>
      {open && (
        <div id={detailId} className="pb-2">
          <KconfigSymbolDetail
            domain={domain}
            entry={entry}
            edit={edit}
            editable={editable}
            onEdit={onEdit}
            onSelect={onOpen}
          />
        </div>
      )}
    </li>
  )
}

// MenuTree browses the catalog's menus, drawing a menu's children only while
// it is open, so a catalog of thousands of options draws only what is shown.
function MenuTree({ menus, ...rest }: RowProps & { menus: MenuNode[] }) {
  const [open, setOpen] = useState<ReadonlySet<string>>(() => new Set())

  // Index the visible nodes by id and find the roots, once per catalog.
  const tree = useMemo(() => {
    const byId = new Map<string, MenuNode>()
    for (const m of menus) if (m.id && (m.visible ?? false)) byId.set(m.id, m)
    const roots = menus.filter(
      (m) => m.id && byId.has(m.id) && !(m.parentId && byId.has(m.parentId)),
    )
    return { byId, roots }
  }, [menus])

  if (tree.roots.length === 0) {
    return (
      <p className="text-foreground-alt/70 text-xs">
        This catalog has no menus to browse. Search for an option by name.
      </p>
    )
  }

  function toggle(id: string) {
    setOpen((cur) => {
      const next = new Set(cur)
      if (!next.delete(id)) next.add(id)
      return next
    })
  }

  return (
    <ul className="flex flex-col">
      {tree.roots.map((node) => (
        <MenuItem
          key={node.id}
          node={node}
          byId={tree.byId}
          open={open}
          onToggleMenu={toggle}
          depth={0}
          {...rest}
        />
      ))}
    </ul>
  )
}

// MenuItem is one node of the menu tree: a menu or choice that opens, a
// comment, or an option row.
function MenuItem({
  node,
  byId,
  open,
  onToggleMenu,
  depth,
  ...rest
}: RowProps & {
  node: MenuNode
  byId: ReadonlyMap<string, MenuNode>
  open: ReadonlySet<string>
  onToggleMenu: (id: string) => void
  depth: number
}) {
  const id = node.id ?? ''

  // An option row draws its symbol from the index.
  const symbol = node.symbolName ? rest.symbols.get(node.symbolName) : undefined
  if (symbol && !(node.isMenu ?? false) && !(node.isChoice ?? false)) {
    return <SymbolRow entry={symbol} {...rest} />
  }

  // A comment is a muted line.
  if (node.isComment ?? false) {
    return (
      <li className="text-foreground-alt/70 min-h-viewer-row px-1 py-1 text-xs">
        {node.title}
      </li>
    )
  }

  // A menu or choice opens to its visible children.
  const children = (node.childIds ?? []).flatMap((c) => byId.get(c) ?? [])
  const expanded = open.has(id)
  return (
    <li>
      <button
        type="button"
        aria-expanded={expanded}
        onClick={() => onToggleMenu(id)}
        className="focus-ring hover:bg-foreground/5 min-h-viewer-row flex w-full items-center gap-1.5 rounded px-1 text-left text-xs"
      >
        <LuChevronRight
          aria-hidden
          className={cn(
            'size-3.5 shrink-0 transition-transform',
            expanded && 'rotate-90',
          )}
        />
        <span className="text-foreground min-w-0 truncate">
          {node.title || node.symbolName}
        </span>
        <span className="text-foreground-alt/70 ml-auto shrink-0 tabular-nums">
          {children.length}
        </span>
      </button>
      {expanded && (
        <ul className="flex flex-col pl-5">
          {children.map((c) => (
            <MenuItem
              key={c.id}
              node={c}
              byId={byId}
              open={open}
              onToggleMenu={onToggleMenu}
              depth={depth + 1}
              {...rest}
            />
          ))}
        </ul>
      )}
    </li>
  )
}
