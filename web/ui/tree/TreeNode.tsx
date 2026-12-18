import React, { DragEvent } from 'react'
import { TreeState } from './TreeState.js'

export interface TreeNode<T = void> {
  id: string
  name: string
  detail?: string
  icon?: React.ReactNode
  children?: TreeNode<T>[]
  // hasChildren marks a node as expandable before its children are loaded.
  hasChildren?: boolean
  // expected is how many children an unloaded node holds, when known, so its
  // loading level draws about that many placeholder rows.
  expected?: number
  // onActivate makes the row a command, such as Show more or Retry: a click,
  // Enter or a double click runs it in place of the Tree's default action.
  onActivate?: () => void
  // muted draws the row as a status line, such as Loading, rather than an
  // item.
  muted?: boolean
  // placeholder draws a muted row as a skeleton bar in the item's shape while
  // its level reads; it is the row's place in that level, from zero, which
  // varies the bar. The name stays the row's accessible name.
  placeholder?: number
  // current marks the item open elsewhere, such as the object a viewer
  // shows, so a person browsing sees where they are.
  current?: boolean
  data?: T
  draggable?: boolean
  onDragStart?: TreeNodeOnDragStart<T>
  icons?: {
    icon: React.ReactNode
    onClick?: (e: React.MouseEvent) => void
    tooltip?: string
  }[]
}

// isExpandable returns whether a node has loaded or not-yet-loaded children.
export function isExpandable<T>(node: TreeNode<T>): boolean {
  return !!node.children?.length || !!node.hasChildren
}

export type TreeNodeOnDragStart<T> = (
  event: DragEvent<HTMLElement>,
  node: TreeNode<T>,
  state: TreeState,
) => void
