import type {
  IJsonBorderNode,
  IJsonModel,
  IJsonRowNode,
  IJsonTabNode,
  IJsonTabSetNode,
} from '@aptre/flex-layout'

import { getTabDisplayName, type ShellTab } from './shell-tab.js'

function normalizeSelectedIndex(
  selected: number | undefined,
  originalChildren: IJsonTabNode[],
  children: IJsonTabNode[],
  emptySelected: number | undefined,
): number | undefined {
  if (children.length === 0 || typeof selected !== 'number') {
    return children.length === 0 ? emptySelected : selected
  }
  if (selected < 0) return selected
  const selectedChildId = originalChildren[selected]?.id
  if (!selectedChildId) return 0
  const nextSelected = children.findIndex(
    (child) => child.id === selectedChildId,
  )
  return nextSelected >= 0 ? nextSelected : 0
}

// reconcileModelWithTabs ensures all tabs in the model exist in global state.
// Shell tab paths and display names are owned by ShellTabsContext, so decoded
// grid URL tabs with no global state entry cannot be rendered correctly.
export function reconcileModelWithTabs(
  model: IJsonModel,
  tabs: ShellTab[],
): IJsonModel {
  const tabsById = new Map(tabs.map((tab) => [tab.id, tab]))

  const reconcileTabNode = (node: IJsonTabNode): IJsonTabNode | null => {
    const tab = node.id ? tabsById.get(node.id) : null
    if (!tab) return null
    return {
      ...node,
      name: getTabDisplayName(tab),
    }
  }

  const reconcileTabChildren = (children: IJsonTabNode[]): IJsonTabNode[] =>
    children.flatMap((child) => {
      const next = reconcileTabNode(child)
      return next ? [next] : []
    })

  const reconcileTabsetNode = (
    node: IJsonTabSetNode,
    keepEmpty: boolean,
  ): IJsonTabSetNode | null => {
    const children = reconcileTabChildren(node.children)
    if (children.length === 0 && !keepEmpty) return null
    return {
      ...node,
      children,
      selected: normalizeSelectedIndex(
        node.selected,
        node.children,
        children,
        0,
      ),
    }
  }

  const reconcileRowNode = (
    node: IJsonRowNode,
    keepEmpty: boolean,
  ): IJsonRowNode | null => {
    const children = node.children.flatMap((child) => {
      const next =
        child.type === 'row'
          ? reconcileRowNode(child, false)
          : reconcileTabsetNode(child, false)
      return next ? [next] : []
    })
    if (children.length === 0 && !keepEmpty) return null
    return {
      ...node,
      children,
    }
  }

  const reconcileBorderNode = (node: IJsonBorderNode): IJsonBorderNode => {
    const children = reconcileTabChildren(node.children)
    return {
      ...node,
      children,
      selected: normalizeSelectedIndex(
        node.selected,
        node.children,
        children,
        -1,
      ),
    }
  }

  return {
    ...model,
    layout: reconcileRowNode(model.layout, true) ?? {
      type: 'row',
      weight: 100,
      children: [],
    },
    borders: model.borders?.map(reconcileBorderNode),
  }
}
