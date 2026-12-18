import { useCallback, useMemo, type ReactNode } from 'react'
import { LuEllipsis, LuExternalLink } from 'react-icons/lu'

import type { NameType } from '@s4wave/web/object/relations/relations.js'
import type { ObjectTreeNode } from '@s4wave/web/space/object-tree.js'
import {
  levelNodes,
  nestLevels,
  type LevelActions,
} from '@s4wave/web/space/tree-levels.js'
import { Tree } from '@s4wave/web/ui/tree/Tree.js'
import { isExpandable, type TreeNode } from '@s4wave/web/ui/tree/TreeNode.js'
import type { TreeStateHandle } from '@s4wave/web/ui/tree/TreeState.js'

import { ObjectActionsMenu, type ObjectWrites } from './ObjectActionsMenu.js'
import { useObjectActionsMenu } from './object-actions-menu-state.js'
import {
  typeNodeId,
  type BrowseTree as BrowseTreeData,
} from './useBrowserRead.js'

// TypeIcon draws a type's icon.
export type TypeIcon = (typeId: string) => ReactNode

// BrowseTreeProps are the props of BrowseTree.
export interface BrowseTreeProps {
  tree: BrowseTreeData
  // state is the grouping's expansion and selection, which the browser keeps
  // across views.
  state: TreeStateHandle
  levelActions: LevelActions
  nameType: NameType
  typeIcon: TypeIcon
  // onOpenObject opens an object in its viewer; absent where the screen
  // offers no object to open.
  onOpenObject?: (objectKey: string) => void
  // writes are the rows' actions; absent where the screen offers none, as
  // offline.
  writes?: ObjectWrites
  // openKey is the object the Space's viewer shows, marked as current.
  openKey?: string
}

/**
 * BrowseTree is the Space's objects as one tree: under their types, or under
 * their keys' path segments. A type or key group opens in place, reading its
 * level a page at a time. Enter or a double click on an object opens it in
 * its viewer; each object row also offers Open and its actions menu, which a
 * right click opens too.
 */
export function BrowseTree({
  tree,
  state,
  levelActions,
  nameType,
  typeIcon,
  onOpenObject,
  writes,
  openKey,
}: BrowseTreeProps) {
  const [treeState, update] = state
  const menu = useObjectActionsMenu()
  const { open: openMenu } = menu

  const nodes = useMemo(() => {
    const { expandedIds } = treeState
    const nested =
      tree.grouping === 'types'
        ? nestLevels(
            tree.types
              .map((t) => typeNode(t.typeId, t.count, nameType, typeIcon))
              .toSorted((a, b) => a.name.localeCompare(b.name)),
            tree.levels,
            expandedIds,
            levelActions,
          )
        : levelNodes('', tree.levels, expandedIds, levelActions)
    return decorateObjects(
      nested,
      typeIcon,
      writes && { writes, openMenu },
      openKey,
    )
  }, [
    tree,
    treeState,
    levelActions,
    nameType,
    typeIcon,
    writes,
    openMenu,
    openKey,
  ])

  // An object opens in its viewer; a type or key group opens in place.
  const handleDefault = useCallback(
    (picked: TreeNode<ObjectTreeNode>[]) => {
      const node = picked[0]
      if (!node?.data) return
      if (!node.data.isVirtual) {
        onOpenObject?.(node.data.objectKey)
        return
      }
      if (!isExpandable(node)) return
      update((prev) => {
        const expandedIds = new Set(prev.expandedIds)
        if (!expandedIds.delete(node.id)) expandedIds.add(node.id)
        return { ...prev, expandedIds }
      })
    },
    [onOpenObject, update],
  )

  const handleContextMenu = useCallback(
    (node: TreeNode<ObjectTreeNode>, e: React.MouseEvent) => {
      const data = node.data
      if (!writes || !data || data.isVirtual) return
      openMenu(data.objectKey, e.clientX, e.clientY)
    },
    [writes, openMenu],
  )

  return (
    <>
      <Tree
        nodes={nodes}
        state={state}
        label={tree.grouping === 'types' ? 'Objects by type' : 'Objects by key'}
        placeholder="No objects"
        onRowDefaultAction={handleDefault}
        onRowContextMenu={handleContextMenu}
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

// typeNode is a type's row: its plural name, icon and count, opening to its
// objects.
function typeNode(
  typeId: string,
  count: number,
  nameType: NameType,
  typeIcon: TypeIcon,
): TreeNode<ObjectTreeNode> {
  return {
    id: typeNodeId(typeId),
    name: nameType(typeId, count !== 1),
    detail: count.toLocaleString(),
    icon: typeIcon(typeId),
    hasChildren: true,
    expected: count,
    data: { objectKey: '', objectType: typeId, isVirtual: true },
  }
}

// RowActions are the presses an object row offers.
interface RowActions {
  writes: ObjectWrites
  openMenu: (objectKey: string, x: number, y: number) => void
}

// decorateObjects gives each object row its type's icon where its level drew
// none, as under a type, marks the object open in the viewer as current, and
// gives its presses when the screen offers them: open the viewer, and the
// actions menu at the press.
function decorateObjects(
  nodes: readonly TreeNode<ObjectTreeNode>[],
  typeIcon: TypeIcon,
  actions: RowActions | undefined,
  openKey: string | undefined,
): TreeNode<ObjectTreeNode>[] {
  return nodes.map((node) => {
    const children =
      node.children &&
      decorateObjects(node.children, typeIcon, actions, openKey)
    const data = node.data
    if (!data || data.isVirtual) return children ? { ...node, children } : node
    const { objectKey } = data
    return {
      ...node,
      children,
      current: !!openKey && objectKey === openKey,
      icon: node.icon ?? typeIcon(data.objectType),
      icons: actions && [
        {
          icon: <LuExternalLink />,
          tooltip: 'Open',
          onClick: () => actions.writes.openViewer(objectKey),
        },
        {
          icon: <LuEllipsis />,
          tooltip: 'Actions',
          onClick: (e) => {
            const box = e.currentTarget.getBoundingClientRect()
            actions.openMenu(objectKey, box.left, box.bottom)
          },
        },
      ],
    }
  })
}
