// Adapted from Beautiful UI's SearchList
// (https://www.beautifului.dev/#search-list).
// Copyright (c) 2026 Shane Levine. Licensed under the MIT License; the full
// license text is in ATTRIBUTION.md.
// SPDX-License-Identifier: MIT
import { useId, useState, type KeyboardEvent } from 'react'
import { LuSearch, LuX } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'

import type { SearchItem } from './search-list.js'

export type { SearchItem } from './search-list.js'

/**
 * SearchList is a search field over its results. The owner holds the query
 * and passes the results for it, so a result may come from an index as well
 * as from matchItems. The list owns only which result the arrow keys point
 * at: Up and Down move it, Enter picks it, and Escape clears the query.
 * A query with no results says so and how to widen it, and a list with
 * nothing to show takes no space. The list scrolls past a few rows and keeps
 * the pointed result in view.
 */
export function SearchList<T extends SearchItem>({
  query,
  results,
  label,
  placeholder,
  empty = 'No results found',
  hint = 'Try a shorter search',
  className,
  onQuery,
  onPick,
}: {
  query: string
  results: readonly T[]
  /** label names the field for assistive technology. */
  label: string
  placeholder?: string
  empty?: string
  hint?: string
  className?: string
  onQuery: (query: string) => void
  onPick: (item: T) => void
}) {
  // at is the result the arrow keys point at; it resets with each query
  // and stays within the results when the owner's list shrinks.
  const [pointed, setPointed] = useState({ query, at: 0 })
  const at = Math.min(
    pointed.query === query ? pointed.at : 0,
    Math.max(0, results.length - 1),
  )
  const point = (i: number) => setPointed({ query, at: i })
  const id = useId()
  const active = results.at(at)
  const none = query.trim() !== '' && results.length === 0

  // onKey moves the pointer, picks the pointed result, or clears the query.
  const onKey = (e: KeyboardEvent<HTMLInputElement>) => {
    // A key that confirms an IME candidate belongs to the composition.
    if (e.nativeEvent.isComposing) return
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      const n = results.length
      if (!n) return
      const next = (at + (e.key === 'ArrowDown' ? 1 : n - 1)) % n
      point(next)
      document
        .getElementById(`${id}-${next}`)
        ?.scrollIntoView({ block: 'nearest' })
    } else if (e.key === 'Enter' && active) {
      e.preventDefault()
      onPick(active)
    } else if (e.key === 'Escape' && query) {
      e.preventDefault()
      onQuery('')
    }
  }

  return (
    <div
      className={cn(
        'bg-popover border-popover-border text-popover-foreground flex min-w-0 flex-col overflow-hidden rounded-lg border',
        className,
      )}
    >
      <div className="border-foreground/8 hover:bg-foreground/3 flex h-10 items-center gap-2 border-b px-3 transition-colors">
        <LuSearch
          aria-hidden
          className="text-foreground-alt size-3.5 shrink-0"
        />
        <input
          role="combobox"
          aria-expanded={results.length > 0}
          aria-controls={results.length > 0 ? `${id}-list` : undefined}
          aria-activedescendant={
            active ? `${id}-${results.indexOf(active)}` : undefined
          }
          aria-autocomplete="list"
          aria-label={label}
          value={query}
          placeholder={placeholder}
          onChange={(e) => onQuery(e.target.value)}
          onKeyDown={onKey}
          className="text-foreground placeholder:text-foreground-alt/70 min-w-0 flex-1 bg-transparent text-sm outline-none"
        />
        {query ? (
          <button
            type="button"
            aria-label="Clear search"
            onClick={() => onQuery('')}
            className="text-foreground-alt hover:bg-foreground/8 hover:text-foreground focus-visible:outline-brand motion-safe:animate-in fade-in-0 grid size-6 cursor-pointer place-items-center rounded-full transition-colors focus-visible:outline-2"
          >
            <LuX className="size-3" />
          </button>
        ) : null}
      </div>

      {none ? (
        <div
          role="status"
          className="motion-safe:animate-in fade-in-0 flex flex-col items-center gap-1 px-4 py-8"
        >
          <span className="bg-foreground/5 text-foreground-alt mb-1.5 grid size-8 place-items-center rounded-md">
            <LuSearch className="size-4" />
          </span>
          <span className="text-foreground text-sm font-medium">{empty}</span>
          <span className="text-foreground-alt text-xs">{hint}</span>
        </div>
      ) : results.length > 0 ? (
        <ul
          id={`${id}-list`}
          role="listbox"
          aria-label={label}
          // Picking with the pointer keeps focus in the field, so the owner
          // sees no blur between the press and the pick.
          onMouseDown={(e) => e.preventDefault()}
          className="m-0 flex max-h-80 list-none flex-col gap-px overflow-y-auto p-1"
        >
          {results.map((item, i) => (
            <li
              key={item.key}
              id={`${id}-${i}`}
              role="option"
              aria-selected={item === active}
              onPointerMove={() => {
                if (i !== at) point(i)
              }}
              onClick={() => onPick(item)}
              className={cn(
                'text-foreground flex min-h-8 shrink-0 cursor-pointer items-center gap-2 rounded-md px-2 text-sm transition-colors',
                item.detail && 'py-1.5',
                item === active && 'bg-foreground/6',
              )}
            >
              {item.icon ? (
                <span
                  aria-hidden
                  className="text-foreground-alt flex size-4 shrink-0 items-center justify-center"
                >
                  {item.icon}
                </span>
              ) : null}
              {item.detail ? (
                <span className="flex min-w-0 flex-1 flex-col">
                  <span className="font-medium">{item.label}</span>
                  <span className="text-foreground-alt line-clamp-2 text-xs">
                    {item.detail}
                  </span>
                </span>
              ) : (
                <span className="min-w-0 flex-1 truncate">{item.label}</span>
              )}
              {item.hint ? (
                <span className="text-foreground-alt shrink-0 text-xs">
                  {item.hint}
                </span>
              ) : null}
            </li>
          ))}
        </ul>
      ) : null}
    </div>
  )
}
