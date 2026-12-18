// Adapted from Beautiful UI's SidebarNav
// (https://www.beautifului.dev/#sidebar-nav).
// Copyright (c) 2026 Shane Levine. Licensed under the MIT License; the full
// license text is in ATTRIBUTION.md.
// SPDX-License-Identifier: MIT
import {
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type KeyboardEvent,
  type PointerEvent,
  type ReactNode,
} from 'react'
import {
  LuPanelLeftClose,
  LuPanelLeftOpen,
  LuSearch,
  LuX,
} from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'

import { matchSidebar, nextRow } from './sidebar-nav.js'
import type { SidebarItem, SidebarGroup } from './sidebar-nav.js'

export type { SidebarItem, SidebarGroup } from './sidebar-nav.js'

// copy fades a label out of a collapsed sidebar, sliding it toward the rail.
const copy = (collapsed: boolean) =>
  cn(
    'transition-[opacity,translate] duration-180 ease-[cubic-bezier(0.16,1,0.3,1)] motion-reduce:transition-none',
    collapsed && 'pointer-events-none -translate-x-2 opacity-0',
  )

// press is the shape of the sidebar's square icon controls.
const press =
  'text-foreground-alt hover:text-foreground hover:bg-foreground/6 focus-visible:outline-brand flex size-8 shrink-0 items-center justify-center rounded-md transition-colors focus-visible:outline-2'

/**
 * SidebarNav is a collapsible navigation column: a header the owner fills,
 * such as a workspace switcher, groups of rows, and a footer. The owner
 * holds the active row and whether the sidebar is collapsed; the sidebar
 * holds the one search open in a group heading, which collapsing closes.
 * The arrow keys, Home and End move between the rows on screen, and a
 * highlight glides to the row under the pointer.
 */
export function SidebarNav({
  label,
  header,
  groups,
  active,
  collapsed = false,
  footer,
  className,
  onPick,
  onCollapse,
}: {
  label: string
  header?: ReactNode
  groups: readonly SidebarGroup[]
  active?: string
  collapsed?: boolean
  footer?: ReactNode
  className?: string
  onPick: (item: SidebarItem, group: string) => void
  /** onCollapse offers the collapse and expand controls. */
  onCollapse?: (collapsed: boolean) => void
}) {
  // search is the group whose heading holds an open field, and its query.
  const [search, setSearch] = useState<{ group: string; query: string }>()
  const open = collapsed ? undefined : search
  const toggled = useRef(false)
  const expand = useRef<HTMLButtonElement>(null)
  const fold = useRef<HTMLButtonElement>(null)

  // The control that was pressed hides, so focus moves to its counterpart.
  useLayoutEffect(() => {
    if (!toggled.current) return
    toggled.current = false
    ;(collapsed ? expand : fold).current?.focus({ preventScroll: true })
  }, [collapsed])

  // toggle collapses or expands, closing the search on the way down.
  const toggle = (next: boolean) => {
    toggled.current = true
    if (next) setSearch(undefined)
    onCollapse?.(next)
  }

  // move steps focus among the rows a person can reach. It takes only keys
  // pressed on a row, so the owner's header and footer controls, and menus
  // they portal, keep their own arrow keys.
  const move = (e: KeyboardEvent<HTMLElement>) => {
    // Rows in a folded group are inert, so they are not counted.
    const target = e.target as HTMLElement
    if (e.defaultPrevented || !target.matches('button[data-row]')) return
    const rows = Array.from(
      e.currentTarget.querySelectorAll<HTMLButtonElement>('button[data-row]'),
    ).filter((row) => !row.closest('[inert]'))
    const at = nextRow(
      e.key,
      rows.indexOf(document.activeElement as HTMLButtonElement),
      rows.length,
    )
    if (at === null) return
    e.preventDefault()
    rows[at]?.focus()
  }

  return (
    <nav
      aria-label={label}
      data-collapsed={collapsed || undefined}
      onKeyDown={move}
      className={cn(
        'relative flex shrink-0 overflow-hidden transition-[width] duration-300 ease-[cubic-bezier(0.16,1,0.3,1)] motion-reduce:transition-none',
        collapsed ? 'w-13' : 'w-56',
        className,
      )}
    >
      <div className="flex min-h-0 w-56 shrink-0 flex-col py-1">
        {header || onCollapse ? (
          <div className="relative mb-2.5 flex h-10 shrink-0 items-center gap-1 px-2">
            <div
              inert={collapsed}
              className={cn(
                'flex min-w-0 flex-1 items-center',
                copy(collapsed),
              )}
            >
              {header}
            </div>
            {onCollapse ? (
              <>
                <button
                  ref={fold}
                  type="button"
                  aria-label="Collapse sidebar"
                  title="Collapse sidebar"
                  inert={collapsed}
                  onClick={() => toggle(true)}
                  className={cn(press, copy(collapsed))}
                >
                  <LuPanelLeftClose aria-hidden className="size-4" />
                </button>
                <button
                  ref={expand}
                  type="button"
                  aria-label="Expand sidebar"
                  title="Expand sidebar"
                  inert={!collapsed}
                  onClick={() => toggle(false)}
                  className={cn(
                    press,
                    'absolute top-1 left-2.5 transition-opacity',
                    !collapsed && 'opacity-0',
                  )}
                >
                  <LuPanelLeftOpen aria-hidden className="size-4" />
                </button>
              </>
            ) : null}
          </div>
        ) : null}

        <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-x-hidden overflow-y-auto">
          {groups.map((g) => (
            <Group
              key={g.key}
              group={g}
              active={active}
              collapsed={collapsed}
              query={open?.group === g.key ? open.query : undefined}
              onSearch={(query) =>
                setSearch(
                  query === undefined ? undefined : { group: g.key, query },
                )
              }
              onPick={(item) => onPick(item, g.key)}
            />
          ))}
        </div>

        {footer ? (
          <div
            inert={collapsed}
            className={cn(
              'border-foreground/8 mx-2 mt-3 w-52 border-t pt-3',
              copy(collapsed),
            )}
          >
            {footer}
          </div>
        ) : null}
      </div>
    </nav>
  )
}

// Group draws one group: its heading or search field, then its rows. query
// is the open search's text, undefined while the search is closed.
function Group({
  group,
  active,
  collapsed,
  query,
  onSearch,
  onPick,
}: {
  group: SidebarGroup
  active?: string
  collapsed: boolean
  query?: string
  onSearch: (query: string | undefined) => void
  onPick: (item: SidebarItem) => void
}) {
  // A group without an icon on every row folds away with the labels.
  const rail = group.items.every((i) => Boolean(i.icon))
  const items =
    query === undefined ? group.items : matchSidebar(group.items, query)
  return (
    <div
      role="group"
      aria-label={group.heading}
      inert={collapsed && !rail}
      className={cn(!rail && copy(collapsed))}
    >
      {group.heading || group.search ? (
        <Heading group={group} query={query} onSearch={onSearch} />
      ) : null}
      <Glide>
        {items.map((item) => (
          <Row
            key={item.key}
            item={item}
            active={item.key === active}
            collapsed={collapsed}
            onPick={() => onPick(item)}
          />
        ))}
        {query?.trim() && items.length === 0 ? (
          <p
            role="status"
            className="text-foreground-alt mx-2 my-0 p-2 text-xs"
          >
            {group.search?.none ?? 'Nothing found'}
          </p>
        ) : null}
      </Glide>
    </div>
  )
}

// Heading is a group's title, and its search control, which grows into a
// field over the title from the right. Escape or the close button clears
// the field and closes it.
function Heading({
  group,
  query,
  onSearch,
}: {
  group: SidebarGroup
  query?: string
  onSearch: (query: string | undefined) => void
}) {
  // The field is open while the sidebar holds a query for this group.
  const open = query !== undefined
  const field = useRef<HTMLInputElement>(null)

  // An opened field takes the cursor once it starts growing.
  useEffect(() => {
    if (open) field.current?.focus({ preventScroll: true })
  }, [open])

  // The title, the control and the field move on one curve.
  const motion =
    'duration-180 ease-[cubic-bezier(0.16,1,0.3,1)] motion-reduce:transition-none'
  return (
    <div className="relative mx-2 mb-1 h-8">
      <h3
        aria-hidden={open || undefined}
        className={cn(
          'text-foreground-alt absolute inset-0 m-0 flex items-center px-2 text-xs font-medium transition-[opacity,translate]',
          motion,
          open && '-translate-x-1 opacity-0',
        )}
      >
        {group.heading}
      </h3>
      {group.search ? (
        <>
          <button
            type="button"
            aria-label={group.search.label}
            title={group.search.label}
            aria-expanded={open}
            inert={open}
            onClick={() => onSearch('')}
            className={cn(press, 'absolute top-0 right-0', open && 'opacity-0')}
          >
            <LuSearch aria-hidden className="size-3.5" />
          </button>
          <div
            inert={!open}
            className={cn(
              'bg-background-primary border-foreground/12 focus-within:border-brand text-foreground-alt absolute top-0 right-0 flex h-8 items-center overflow-hidden rounded-md border transition-[width,opacity]',
              motion,
              open ? 'w-full opacity-100' : 'w-8 opacity-0',
            )}
          >
            <LuSearch aria-hidden className="ml-2 size-3.5 shrink-0" />
            <input
              ref={field}
              value={query ?? ''}
              onChange={(e) => onSearch(e.target.value)}
              onKeyDown={(e) => {
                if (e.key !== 'Escape') return
                e.preventDefault()
                onSearch(undefined)
              }}
              aria-label={group.search.label}
              placeholder={group.search.label}
              spellCheck={false}
              className="text-foreground placeholder:text-foreground-alt/60 ml-1.5 min-w-0 flex-1 bg-transparent text-xs outline-none"
            />
            <button
              type="button"
              aria-label="Close search"
              title="Close search"
              onClick={() => onSearch(undefined)}
              className={cn(press, 'size-7')}
            >
              <LuX aria-hidden className="size-3.5" />
            </button>
          </div>
        </>
      ) : null}
    </div>
  )
}

// Row is one item: its icon, label and count. The active row keeps a tint
// that gives way to the glide highlight while the pointer is over the group.
function Row({
  item,
  active,
  collapsed,
  onPick,
}: {
  item: SidebarItem
  active: boolean
  collapsed: boolean
  onPick: () => void
}) {
  return (
    <button
      type="button"
      data-row=""
      title={item.label}
      aria-current={active ? 'page' : undefined}
      onClick={onPick}
      className={cn(
        'focus-visible:outline-brand relative z-10 mx-2 flex h-8 items-center gap-1.5 rounded-md px-2 text-left text-sm font-medium transition-[background-color,color,scale] duration-150 focus-visible:outline-2 active:scale-[0.98]',
        active
          ? 'bg-foreground/8 text-foreground group-hover/glide:bg-transparent'
          : 'text-foreground-alt hover:text-foreground',
      )}
    >
      {item.icon ? (
        <span
          aria-hidden
          className="flex size-5 shrink-0 items-center justify-center"
        >
          {item.icon}
        </span>
      ) : null}
      <span className={cn('min-w-0 flex-1 truncate', copy(collapsed))}>
        {item.label}
      </span>
      {item.count !== undefined ? (
        <span
          className={cn(
            'text-foreground-alt shrink-0 text-xs tabular-nums',
            copy(collapsed),
          )}
        >
          {item.count}
        </span>
      ) : null}
    </button>
  )
}

// Glide draws a highlight behind the row under the pointer, which slides
// from row to row as the pointer moves and fades when it leaves the group.
function Glide({ children }: { children: ReactNode }) {
  // glide is false on the move that brings the highlight in, so it appears
  // on its row rather than sliding from where it last faded.
  const [at, setAt] = useState({
    top: 0,
    height: 0,
    shown: false,
    glide: false,
  })

  // follow moves the highlight to the row under the pointer.
  const follow = (e: PointerEvent<HTMLDivElement>) => {
    // Only rows of this group carry the highlight.
    const row = (e.target as Element).closest<HTMLElement>('[data-row]')
    if (!row || !e.currentTarget.contains(row)) return
    const top = row.offsetTop
    const height = row.offsetHeight
    setAt((was) =>
      was.shown && was.top === top && was.height === height
        ? was
        : { top, height, shown: true, glide: was.shown },
    )
  }

  return (
    <div
      className="group/glide relative flex flex-col gap-px"
      onPointerMove={follow}
      onPointerLeave={() => setAt((was) => ({ ...was, shown: false }))}
    >
      <span
        aria-hidden
        style={{
          '--glide-height': `${at.height}px`,
          '--glide-top': `${at.top}px`,
        }}
        className={cn(
          'bg-foreground/6 pointer-events-none absolute inset-x-2 top-0 h-(--glide-height) translate-y-(--glide-top) rounded-md transition-[translate,height,opacity] duration-150 ease-out motion-reduce:transition-none',
          !at.glide && 'transition-none',
          !at.shown && 'opacity-0',
        )}
      />
      {children}
    </div>
  )
}
