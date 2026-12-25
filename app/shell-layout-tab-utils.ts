import { Actions, DockLocation, Model } from '@aptre/flex-layout'

import {
  DEFAULT_HOME_TAB,
  getSessionPathFromPath,
  type ShellTab,
  generateTabId,
  getTabDisplayName,
  getTabNameFromPath,
} from '@s4wave/app/shell-tab.js'

// addShellModelTab projects a Shell Tab into its requested FlexLayout tabset.
export function addShellModelTab(
  model: Model,
  tabsetId: string,
  tab: ShellTab,
  component: string,
): void {
  // Store hydration and a committed tab callback can report the same tab.
  // Preserve that node and move it to the requested tabset instead of
  // duplicating it.
  const existing = model.getNodeById(tab.id)
  if (existing) {
    if (existing.getType() !== 'tab') {
      throw new Error(
        `Shell tab ID collides with ${existing.getType()} node: ${tab.id}`,
      )
    }
    const parent = existing.getParent()
    if (parent?.getType() !== 'tabset' || parent.getId() !== tabsetId) {
      model.doAction(
        Actions.moveNode(tab.id, tabsetId, DockLocation.CENTER, -1, false),
      )
    }
    return
  }

  model.doAction(
    Actions.addNode(
      {
        type: 'tab',
        id: tab.id,
        name: getTabDisplayName(tab),
        component,
      },
      tabsetId,
      DockLocation.CENTER,
      -1,
      false,
    ),
  )
}

// addAndSelectShellModelTab adds a shell tab node and makes it active.
export function addAndSelectShellModelTab(
  model: Model,
  tabsetId: string,
  tab: ShellTab,
  component: string,
): void {
  addShellModelTab(model, tabsetId, tab, component)
  model.doAction(Actions.selectTab(tab.id))
}

// canSplitShellModelTab reports whether the tab shares its tabset, so that
// moving it beside the others leaves both sides with a tab.
export function canSplitShellModelTab(
  model: Model,
  tabId: string | undefined,
): boolean {
  const parent = tabId ? model.getNodeById(tabId)?.getParent() : undefined
  return parent?.getType() === 'tabset' && parent.getChildren().length > 1
}

// splitShellModelTab moves the tab into a new pane at the right of its tabset,
// as dragging it to the right edge does.
export function splitShellModelTab(model: Model, tabId: string): void {
  if (!canSplitShellModelTab(model, tabId)) return
  const tabsetId = model.getNodeById(tabId)!.getParent()!.getId()
  model.doAction(Actions.moveNode(tabId, tabsetId, DockLocation.RIGHT, -1))
}

// buildPathTab builds a tab for a specific shell path.
export function buildPathTab(path: string): ShellTab {
  return {
    id: generateTabId(),
    name: getTabNameFromPath(path),
    path,
  }
}

// buildContextualShellTab builds a new tab based on the current shell path.
export function buildContextualShellTab(path: string | undefined): ShellTab {
  const sessionPath = path ? getSessionPathFromPath(path) : null
  return {
    id: generateTabId(),
    name: sessionPath ? getTabNameFromPath(sessionPath) : DEFAULT_HOME_TAB.name,
    path: sessionPath ?? DEFAULT_HOME_TAB.path,
  }
}

// findShellTab returns the tab with the given ID if it exists.
export function findShellTab(
  tabs: ShellTab[],
  tabId: string | null | undefined,
): ShellTab | undefined {
  if (!tabId) return undefined
  return tabs.find((tab) => tab.id === tabId)
}

// cloneShellTab copies a shell tab into a new tab ID.
export function cloneShellTab(tab: ShellTab): ShellTab {
  return {
    id: generateTabId(),
    name: tab.name,
    path: tab.path,
    customName: tab.customName,
  }
}

// getShellPaneSizes returns the number of tabs in each pane, such as "2,1".
export function getShellPaneSizes(model: Model): string {
  const sizes: number[] = []
  model.visitNodes((node) => {
    if (node.getType() === 'tabset') sizes.push(node.getChildren().length)
  })
  return sizes.join(',')
}

// countShellModelTabs returns the number of tab nodes in a layout model.
export function countShellModelTabs(model: Model | null): number {
  if (!model) return 0

  let count = 0
  model.visitNodes((node) => {
    if (node.getType() === 'tab') {
      count++
    }
  })
  return count
}

// getShellTabsetId returns the parent tabset ID for a tab node if present.
export function getShellTabsetId(
  model: Model,
  tabId: string | null | undefined,
): string | null {
  if (!tabId) return null

  const node = model.getNodeById(tabId)
  if (!node || node.getType() !== 'tab') return null

  const parent = node.getParent()
  if (!parent || parent.getType() !== 'tabset') return null

  return parent.getId()
}
