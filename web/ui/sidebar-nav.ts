// Adapted from Beautiful UI's SidebarNav
// (https://www.beautifului.dev/#sidebar-nav).
// Copyright (c) 2026 Shane Levine. Licensed under the MIT License; the full
// license text is in ATTRIBUTION.md.
// SPDX-License-Identifier: MIT
import type { ReactNode } from 'react'

/** SidebarItem is one row: a page, a room, a chat. */
export type SidebarItem = {
  key: string
  label: string
  icon?: ReactNode
  /** count sits at the row's end, such as unread messages or 3/10 seats. */
  count?: ReactNode
}

/**
 * SidebarGroup is a run of rows under an optional heading. A group whose
 * rows all have icons is a rail: collapsed, it keeps its icons. Any other
 * group folds away with the labels. search lets the person filter the
 * group's rows by label from its heading.
 */
export type SidebarGroup = {
  key: string
  heading?: string
  items: readonly SidebarItem[]
  search?: { label: string; none?: string }
}

/** matchSidebar keeps the items whose label holds the query, ignoring case. */
export function matchSidebar(
  items: readonly SidebarItem[],
  query: string,
): readonly SidebarItem[] {
  const q = query.trim().toLowerCase()
  return q ? items.filter((i) => i.label.toLowerCase().includes(q)) : items
}

/**
 * nextRow is the row a key moves focus to among count rows, from current
 * (-1 when no row has focus), or null when the key does not move it.
 */
export function nextRow(
  key: string,
  current: number,
  count: number,
): number | null {
  if (count === 0) return null
  switch (key) {
    case 'ArrowDown':
      return current < 0 ? 0 : Math.min(current + 1, count - 1)
    case 'ArrowUp':
      return current < 0 ? count - 1 : Math.max(current - 1, 0)
    case 'Home':
      return 0
    case 'End':
      return count - 1
    default:
      return null
  }
}
