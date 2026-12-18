// Adapted from Beautiful UI's SearchList
// (https://www.beautifului.dev/#search-list).
// Copyright (c) 2026 Shane Levine. Licensed under the MIT License; the full
// license text is in ATTRIBUTION.md.
// SPDX-License-Identifier: MIT
import type { ReactNode } from 'react'

/**
 * SearchItem is one result: a stable key, its line, an optional hint at the
 * line's end and an optional detail line under it, such as a summary.
 */
export type SearchItem = {
  key: string
  label: string
  hint?: string
  detail?: string
  icon?: ReactNode
}

/**
 * matchItems keeps the items whose label holds the query, ignoring case. An
 * empty query keeps the first `rest` items, as a list of suggestions.
 */
export function matchItems<T extends SearchItem>(
  items: readonly T[],
  query: string,
  rest = 5,
): T[] {
  // Match on the trimmed query; nothing typed shows the suggestions.
  const q = query.trim().toLowerCase()
  if (!q) return items.slice(0, rest)
  return items.filter((i) => i.label.toLowerCase().includes(q))
}
