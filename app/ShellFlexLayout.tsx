/* eslint-disable react-doctor/no-giant-component */
import {
  type DragEvent as ReactDragEvent,
  useCallback,
  useEffect,
  useEffectEvent,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from 'react'
import { useLatestRef } from '@aptre/bldr-react'
import {
  OptimizedLayout,
  Actions,
  BorderNode,
  ITabRenderValues,
  ITabSetRenderValues,
  IJsonModel,
  Model,
  TabNode,
  TabSetNode,
} from '@aptre/flex-layout'
import { LuExternalLink, LuPlus, LuX } from 'react-icons/lu'

import { CliTerminalSessionProvider } from '@s4wave/app/terminal/CliTerminalSessionProvider.js'
import { usePhoneShell } from '@s4wave/web/hooks/usePhoneShell.js'
import { BASE_MODEL } from '@s4wave/web/layout/layout.js'
import {
  useAppEnvironment,
  useAppNavigation,
} from '@s4wave/web/sdk/app/environment.js'
import {
  ShellTab,
  getTabDisplayName,
  getTabNameFromPath,
} from '@s4wave/app/shell-tab.js'
import { useStateAtom } from '@s4wave/web/state/state.js'
import {
  TabContextProvider,
  type TabContextValue,
} from '@s4wave/web/object/TabContext.js'
import {
  ShellTabStateProvider,
  ShellTabsProvider,
  type OpenShellTabOptions,
} from './ShellTabContext.js'
import { useCommand } from '@s4wave/web/command/useCommand.js'
import { useShellTabs } from './shell-tab-context.js'
import type { ShellDocumentEntry } from './ShellDocumentEntry.js'
import {
  addAndSelectShellModelTab,
  addShellModelTab,
  buildContextualShellTab,
  buildPathTab,
  canSplitShellModelTab,
  getShellPaneSizes,
  cloneShellTab,
  countShellModelTabs,
  findShellTab,
  getShellTabsetId,
  splitShellModelTab,
} from './shell-layout-tab-utils.js'
import {
  ShellTabContextMenu,
  type ShellTabContextMenuState,
} from './ShellTabContextMenu.js'
import { ShellTabContent } from './ShellTabContent.js'
import { reconcileModelWithTabs } from './shell-grid-reconcile.js'
import { ShellTabCloseButton } from './ShellTabCloseButton.js'
import { ShellTabLabel } from './ShellTabLabel.js'
import {
  encodeGridLayout,
  encodeGridLayoutStructure,
  getActiveTabsetId,
  getSelectedTabId,
  getTabIdsFromModel,
  hasGridLayout,
  decodeGridLayout,
  applyLocalStateToModel,
  SHELL_GRID_BASE_MODEL,
} from './shell-grid-utils.js'
import { buildShellExternalDrag } from './shell-app-drag.js'
import { openShellTabInNewTab, popoutTabLabel } from './shell-popout.js'
import { ShellHistoryButtons } from './ShellHistoryButtons.js'

function isTabNode(node: { getType(): string } | undefined): node is TabNode {
  return node?.getType() === 'tab'
}

// isTopRightTabSet reports whether node is the top-right tabset, whose strip
// ends at the window's top-right corner and holds the history buttons. Before
// the first layout every rect is empty, so the last tabset visited wins.
function isTopRightTabSet(
  model: Model,
  node: TabSetNode | BorderNode,
): boolean {
  let best: TabSetNode | undefined
  model.visitNodes((n) => {
    if (n.getType() !== 'tabset') return
    const r = n.getRect()
    const b = best?.getRect()
    if (
      !b ||
      r.y < b.y - 2 ||
      (r.y <= b.y + 2 && r.getRight() >= b.getRight())
    ) {
      best = n as TabSetNode
    }
  })
  return best === node
}

// MENU_COLLAPSE_WIDTH is the top-left tabset width below which the menu bar
// collapses to the logo. Mirrors the page-width `narrow` breakpoint (640px),
// re-based onto the overlay's container instead of the viewport.
const MENU_COLLAPSE_WIDTH = 640

// findTopLeftStrip returns the top-left tab strip element in the shell layout,
// which is the container the menu-bar overlay sits over. Nested FlexLayouts
// inside tab content are excluded. Returns null when no strip is present yet.
function findTopLeftStrip(container: HTMLElement): HTMLElement | null {
  const strips = Array.from(
    container.querySelectorAll<HTMLElement>(
      '.flexlayout__tabset_tabbar_outer_top',
    ),
  ).filter((el) => el.closest('.shell-flexlayout') === container)
  if (strips.length === 0) return null
  return strips.reduce((best, el) => {
    const a = el.getBoundingClientRect()
    const b = best.getBoundingClientRect()
    if (a.top < b.top - 2) return el
    if (a.top <= b.top + 2 && a.left < b.left) return el
    return best
  })
}

// noopAddTab stubs tab addition, and noopNavigateTab stubs navigation for
// TabContextValue in the shell overlay scope.
const noopAddTab = () => Promise.resolve({ tabId: '' })
const noopNavigateTab = () => Promise.resolve({})

// SHELL_TABS_STORAGE_KEY is the sessionStorage key for shell layout state.
const SHELL_TABS_STORAGE_KEY = 'shell-tabs-layout'
const SHELL_TABS_NONCE = 4

// buildDefaultModel creates a FlexLayout model for the shell tabs.
// Note: Tab paths are NOT stored in the model config: they come from tabs
// state only.
function buildDefaultModel(tabs: ShellTab[], activeTabId: string): IJsonModel {
  return {
    ...BASE_MODEL,
    global: {
      ...BASE_MODEL.global,
      tabEnableClose: false,
      tabSetEnableMaximize: false,
      tabSetEnableDivide: true,
      tabSetEnableDeleteWhenEmpty: false,
      splitterSize: 4,
      splitterExtra: 4,
      enableEdgeDock: true,
    },
    layout: {
      type: 'row',
      weight: 100,
      children: [
        {
          type: 'tabset',
          id: 'shell-tabset',
          weight: 100,
          selected: Math.max(
            0,
            tabs.findIndex((t) => t.id === activeTabId),
          ),
          children: tabs.map((tab) => ({
            type: 'tab',
            id: tab.id,
            name: getTabDisplayName(tab),
            component: 'shell-content',
          })),
        },
      ],
    },
  }
}

// loadModelFromStorage loads the FlexLayout model from sessionStorage.
// If the stored model is a grid layout (multiple tabsets), ignore it and rebuild.
function loadModelFromStorage(
  tabs: ShellTab[],
  activeTabId: string,
  storage: Storage,
): IJsonModel {
  try {
    const stored = storage.getItem(SHELL_TABS_STORAGE_KEY)
    if (stored) {
      const parsed = JSON.parse(stored) as unknown
      if (typeof parsed === 'object' && parsed !== null) {
        const parsedObj = parsed as Record<string, unknown>
        if (Number(parsedObj.nonce) === SHELL_TABS_NONCE) {
          // Check if the stored model has a grid layout: if so, don't use it
          // ShellTabStrip is for single-tabset mode only
          const model = parsedObj.model as IJsonModel | undefined
          if (model) {
            let tabsetCount = 0
            const countTabsets = (node: {
              type?: string
              children?: unknown[]
            }) => {
              if (node.type === 'tabset') tabsetCount++
              if (node.children && Array.isArray(node.children)) {
                for (const child of node.children) {
                  countTabsets(child as { type?: string; children?: unknown[] })
                }
              }
            }
            if (model.layout) {
              countTabsets(model.layout)
            }
            if (tabsetCount <= 1) {
              return model
            }
          }
        }
      }
    }
  } catch {
    // Ignore parse errors
  }
  return buildDefaultModel(tabs, activeTabId)
}

// saveModelToStorage saves the FlexLayout model to sessionStorage.
function saveModelToStorage(model: IJsonModel, storage: Storage): void {
  try {
    storage.setItem(
      SHELL_TABS_STORAGE_KEY,
      JSON.stringify({ nonce: SHELL_TABS_NONCE, model }),
    )
  } catch {
    // Ignore storage errors
  }
}

// syncTabsStateToModel keeps the FlexLayout model aligned with the shell tab
// state, including state-only tab additions and selections. A tab missing from
// the model joins the active tabset, whose ID in a grid differs from
// shell-tabset. Adding to a missing tabset does nothing, which leaves the
// committed-tab callback to add the tab alone: its intermediate model, with
// the tab present but unselected, then reads as a user selecting the old tab.
function syncTabsStateToModel(
  model: Model,
  tabs: ShellTab[],
  activeTabId: string,
): void {
  const modelTabIds = new Set<string>()
  let selectedTabId: string | null = null

  model.visitNodes((node) => {
    if (node.getType() === 'tab') {
      modelTabIds.add(node.getId())
    }
    if (node.getType() === 'tabset') {
      const tabset = node as TabSetNode
      const selected = tabset.getSelectedNode()
      if (selected) {
        selectedTabId = selected.getId()
      }
    }
  })

  const tabIds = new Set(tabs.map((t) => t.id))
  const tabsetId = getActiveTabsetId(model) ?? 'shell-tabset'

  for (const tab of tabs) {
    if (!modelTabIds.has(tab.id)) {
      addShellModelTab(model, tabsetId, tab, 'shell-content')
    }
    const node = model.getNodeById(tab.id)
    if (node && node.getType() === 'tab') {
      const tabNode = node as TabNode
      const displayName = getTabDisplayName(tab)
      if (tabNode.getName() !== displayName) {
        model.doAction(
          Actions.updateNodeAttributes(tab.id, { name: displayName }),
        )
      }
    }
  }

  for (const tabId of modelTabIds) {
    if (!tabIds.has(tabId)) {
      model.doAction(Actions.deleteTab(tabId))
    }
  }

  if (activeTabId !== selectedTabId && model.getNodeById(activeTabId)) {
    model.doAction(Actions.selectTab(activeTabId))
  }
}

/** ShellTabStripProps supplies shell content and an optional document entry. */
export interface ShellTabStripProps {
  children?: React.ReactNode
  entry?: ShellDocumentEntry
}

/** ShellTabStrip provides draggable tabs and transitions to grid mode when a tab is split. */
export function ShellTabStrip({ children, entry }: ShellTabStripProps) {
  return (
    <ShellTabsProvider entry={entry}>
      <CliTerminalSessionProvider>
        <ShellTabStripInner>{children}</ShellTabStripInner>
      </CliTerminalSessionProvider>
    </ShellTabsProvider>
  )
}

function ShellTabStripInner({
  children,
}: Pick<ShellTabStripProps, 'children'>) {
  const environment = useAppEnvironment()
  const { getAppPath, setAppPath, subscribe } = useAppNavigation()
  const {
    tabs,
    activeTabId,
    addShellTab,
    selectShellTab,
    retainShellTabs,
    closeShellTab,
    updateTabPath,
    startRenaming,
    registerActiveTabsetPathOpener,
  } = useShellTabs()

  const [, setHasEngaged] = useStateAtom<boolean>(null, 'hasEngaged', false)
  const hasMarkedEngagedRef = useRef(false)
  const markShellEngaged = useCallback(() => {
    if (hasMarkedEngagedRef.current) return
    hasMarkedEngagedRef.current = true
    setHasEngaged(true)
  }, [setHasEngaged])

  // Reference the latest tabs without causing re-renders.
  const tabsRef = useLatestRef(tabs)

  // Check if the shell is in grid mode (URL starts with /g/)
  const isGridMode = useCallback(() => {
    return getAppPath().startsWith('/g/')
  }, [getAppPath])
  const routePath = useSyncExternalStore(subscribe, getAppPath, getAppPath)
  const isPhoneShell = usePhoneShell()

  // Initialize the model from storage or the default model, and sync the URL
  // during initialization. This initialization avoids calling setState in the
  // sync effect. A grid deep link is decoded here so the first paint already
  // shows the split, and the decoded path travels with it: the hash effect
  // must not decode the same URL a second time and throw this model away.
  const [initial] = useState(() => {
    const path = getAppPath()
    const gridData = path.startsWith('/g/') ? path.slice(3) : ''
    const decoded = gridData
      ? decodeGridLayout(gridData, SHELL_GRID_BASE_MODEL)
      : null
    const jsonModel = decoded
      ? reconcileModelWithTabs(decoded.model, tabs)
      : loadModelFromStorage(tabs, activeTabId, environment.documentStorage)
    const m = Model.fromJson(jsonModel)
    if (decoded) {
      applyLocalStateToModel(m, decoded.localState)
      // Grid mode keeps FlexLayout's own tabset behavior: panes are draggable
      // and an emptied one disappears. Only normal mode pins the layout to a
      // single fixed tabset.
      return {
        model: m,
        gridPath: path,
        structure: encodeGridLayoutStructure(m),
      }
    }
    m.doAction(
      Actions.updateModelAttributes({
        tabSetEnableDeleteWhenEmpty: false,
        tabSetEnableDrag: false,
        tabEnableDrag: false,
      }),
    )
    return { model: m, gridPath: null, structure: null }
  })
  const [model, setModel] = useState<Model>(initial.model)
  // FlexLayout changes its model in place. paneSizes holds how many tabs each
  // pane has, so that what a tab can do is drawn again when a tab moves.
  const [, setPaneSizes] = useState('')

  const gridPathRef = useRef<string | null>(initial.gridPath)
  const gridStructureRef = useRef<string | null>(initial.structure)
  const initializedRef = useRef(false)

  // A deep link or back/forward navigation can supply a new grid structure
  // without remounting ShellTabStripInner. Replace only the model. Tab nodes
  // retain their stable IDs and OptimizedLayout remains mounted.
  useEffect(() => {
    const path = getAppPath()
    if (!path.startsWith('/g/')) {
      if (gridPathRef.current !== null) {
        const next = Model.fromJson(
          buildDefaultModel(tabsRef.current, activeTabId),
        )
        // Normal mode configures the layout as one fixed tabset. The default
        // model does not carry those attributes, so a rebuild that skipped
        // them would leave FlexLayout's draggable tabsets on in a mode that
        // has nowhere to drag them to.
        next.doAction(
          Actions.updateModelAttributes({
            tabSetEnableDeleteWhenEmpty: false,
            tabSetEnableDrag: false,
            tabEnableDrag: tabsRef.current.length >= 2,
          }),
        )
        gridPathRef.current = null
        gridStructureRef.current = null
        setModel(next)
      }
      return
    }
    if (gridPathRef.current === path) return
    const decoded = decodeGridLayout(path.slice(3), SHELL_GRID_BASE_MODEL)
    if (!decoded) {
      // A grid deep link that does not decode has no layout to show. Return
      // home rather than leaving the shell on a URL it cannot render.
      queueMicrotask(() => setAppPath('/'))
      return
    }
    const next = Model.fromJson(
      reconcileModelWithTabs(decoded.model, tabsRef.current),
    )
    applyLocalStateToModel(next, decoded.localState)
    gridPathRef.current = path
    gridStructureRef.current = encodeGridLayoutStructure(next)
    setModel(next)
  }, [activeTabId, routePath, tabs, setAppPath, getAppPath, tabsRef])
  const didSyncEntryRef = useRef(false)
  const lastSyncedActiveTabIdRef = useRef(activeTabId)
  const suppressedHashPathRef = useRef<string | null>(null)
  const pendingLocalHashIntentRef = useRef<{
    tabId: string
    path: string
  } | null>(null)
  const projectingTabsToModelRef = useRef(false)

  // openPathInFlexTabset opens a path as a shell tab for command handlers such
  // as the terminal opener. In a split the tab belongs to whichever tabset the
  // user is working in, and the route stays on the grid URL: writing the tab's
  // own path there would collapse the split the command was invoked from.
  const openPathInFlexTabset = useCallback(
    (path: string, options: OpenShellTabOptions = {}) => {
      const select = options.select ?? true
      const gridMode = isGridMode()
      const tabsetId = gridMode
        ? (getActiveTabsetId(model) ?? 'shell-tabset')
        : 'shell-tabset'
      const existingTab = options.focusExisting
        ? tabsRef.current.find(
            (tab) => tab.path === path && model.getNodeById(tab.id),
          )
        : undefined

      if (existingTab) {
        if (select) {
          selectShellTab(existingTab.id)
          model.doAction(Actions.selectTab(existingTab.id))
        }
        return existingTab.id
      }

      const newTab = buildPathTab(path)
      addShellTab(newTab, {
        afterTabId: options.afterTabId,
        select,
        onCommitted: () => {
          if (select) {
            // Publish the route through the active-tab effect after selection commits.
            addAndSelectShellModelTab(model, tabsetId, newTab, 'shell-content')
          } else {
            addShellModelTab(model, tabsetId, newTab, 'shell-content')
          }
        },
      })
      return newTab.id
    },
    [addShellTab, isGridMode, model, selectShellTab, tabsRef],
  )

  useEffect(
    () => registerActiveTabsetPathOpener(openPathInFlexTabset),
    [openPathInFlexTabset, registerActiveTabsetPathOpener],
  )

  // Keep the single-tabset model aligned with tab state, including state-only
  // tab additions from command handlers and cross-window storage hydration.
  useEffect(() => {
    projectingTabsToModelRef.current = true
    try {
      syncTabsStateToModel(model, tabs, activeTabId)
    } finally {
      projectingTabsToModelRef.current = false
    }
  }, [model, tabs, activeTabId])

  // Only enable tab dragging when there are at least 2 tabs (can't create
  // splits with 1 tab)
  const canDrag = tabs.length >= 2
  useEffect(() => {
    if (model.toJson().global?.tabEnableDrag === canDrag) return
    model.doAction(Actions.updateModelAttributes({ tabEnableDrag: canDrag }))
  }, [model, canDrag])

  // handleHashChange adopts back and forward navigation into the active tab.
  const handleHashChange = useEffectEvent(() => {
    if (!initializedRef.current) return
    // Don't handle hash changes in grid mode
    if (isGridMode()) return

    const currentPath = getAppPath()
    if (suppressedHashPathRef.current === currentPath) {
      suppressedHashPathRef.current = null
      return
    }
    const activeTab = tabs.find((t) => t.id === activeTabId)
    if (!activeTab || activeTab.path === currentPath) return

    // Check if the node still exists in the model before updating
    const tabNode = model.getNodeById(activeTabId)
    if (!isTabNode(tabNode)) return

    // Update the current tab's path in tabs state (model doesn't store paths)
    const updated = {
      ...activeTab,
      path: currentPath,
      name: getTabNameFromPath(currentPath),
    }
    pendingLocalHashIntentRef.current = {
      tabId: activeTabId,
      path: currentPath,
    }
    void updateTabPath(activeTabId, currentPath).then((committed) => {
      const pendingLocalPath = pendingLocalHashIntentRef.current
      if (
        committed ||
        pendingLocalPath?.tabId !== activeTabId ||
        pendingLocalPath.path !== currentPath
      ) {
        return
      }
      pendingLocalHashIntentRef.current = null
      const committedTab = tabsRef.current.find((tab) => tab.id === activeTabId)
      if (!committedTab || committedTab.path === getAppPath()) return
      suppressedHashPathRef.current = committedTab.path
      setAppPath(committedTab.path)
    })
    // Update the tab name in the model outside the setTabs updater to avoid
    // triggering Layout.setState during an existing state transition.
    const displayName = getTabDisplayName(updated)
    if (tabNode.getName() !== displayName) {
      model.doAction(
        Actions.updateNodeAttributes(activeTabId, {
          name: displayName,
        }),
      )
    }
    markShellEngaged()
  })

  // Apply the provider's committed active record to the FlexLayout model.
  useEffect(() => {
    if (didSyncEntryRef.current || isGridMode() || tabs.length === 0) return
    didSyncEntryRef.current = true
    if (activeTabId) {
      model.doAction(Actions.selectTab(activeTabId))
    }
    initializedRef.current = true
    markShellEngaged()
    handleHashChange()
  }, [activeTabId, isGridMode, markShellEngaged, model, tabs])

  // Sync URL hash when active tab selection changes (after initialization).
  // Tab path changes are owned by the route/hash listeners and should not
  // drive the URL back to a stale tab snapshot during navigation.
  useEffect(() => {
    if (!initializedRef.current) return
    const pendingLocalPath = pendingLocalHashIntentRef.current
    if (pendingLocalPath?.tabId !== activeTabId) {
      pendingLocalHashIntentRef.current = null
    } else if (pendingLocalPath.path === getAppPath()) {
      return
    }
    // Don't sync URL in grid mode
    if (isGridMode()) return
    if (lastSyncedActiveTabIdRef.current === activeTabId) return
    lastSyncedActiveTabIdRef.current = activeTabId

    const activeTab = findShellTab(tabsRef.current, activeTabId)
    if (activeTab && activeTab.path !== getAppPath()) {
      setAppPath(activeTab.path)
    }
  }, [activeTabId, isGridMode, setAppPath, getAppPath, tabsRef])

  // Listen for hash changes (back/forward navigation).
  useEffect(() => {
    const onHashChange = () => {
      handleHashChange()
    }
    return subscribe(onHashChange)
  }, [subscribe])

  // onRenderTab customizes the tab button label with inline rename support.
  // Uses the display name (custom or auto-derived) from tabs state.
  const onRenderTab = useCallback(
    (node: TabNode, renderValues: ITabRenderValues) => {
      const tabId = node.getId()
      const tab = findShellTab(tabsRef.current, tabId)
      if (tab) {
        renderValues.content = <ShellTabLabel tab={tab} />
        if (!isPhoneShell && tabsRef.current.length > 1) {
          renderValues.buttons.push(
            <ShellTabCloseButton
              key="close"
              tab={tab}
              onClose={closeShellTab}
            />,
          )
        }
      }
    },
    [tabsRef, isPhoneShell, closeShellTab],
  )

  // renderTab renders content for each tab.
  // The path comes from tabs state via the ref (single source of truth).
  // Using the ref ensures stable callback identity to prevent FlexLayout
  // re-renders.
  // Grid mode is not passed down: the content survives the mode transition, so
  // it reads the live mode from the shell context itself.
  const renderTab = useCallback(
    (node: TabNode) => {
      const tabId = node.getId()
      const tab = findShellTab(tabsRef.current, tabId)
      const path = tab?.path ?? '/'
      return <ShellTabContent tabId={tabId} path={path} />
    },
    [tabsRef],
  )

  // Handle model changes: sync tabs state, check for grid mode transition
  const handleModelChange = useCallback(
    (newModel: Model) => {
      // A drag starts in the pinned single-tabset model. Once it creates a
      // grid, empty tabsets must collapse so later model projection cannot
      // target a stale pane.
      if (
        hasGridLayout(newModel) &&
        newModel.toJson().global?.tabSetEnableDeleteWhenEmpty === false
      ) {
        newModel.doAction(
          Actions.updateModelAttributes({ tabSetEnableDeleteWhenEmpty: true }),
        )
      }

      setModel(newModel)
      setPaneSizes(getShellPaneSizes(newModel))

      // Save to sessionStorage.
      saveModelToStorage(newModel.toJson(), environment.documentStorage)

      // The provider owns state-to-model projection. FlexLayout reports each
      // synchronous intermediate action, so do not reconcile partial models
      // back into provider state during that directional projection.
      if (projectingTabsToModelRef.current) return

      // A fresh entry has no active ID until its record commits. FlexLayout's
      // default first selection is not authoritative during that window.
      if (!activeTabId) return

      // A grid route is valid only after every model tab has a committed
      // Shell Tab record. External drops add the model node before their
      // serialized store mutation commits.
      if (hasGridLayout(newModel)) {
        const committedTabIds = new Set(tabsRef.current.map((tab) => tab.id))
        if (
          !getTabIdsFromModel(newModel).every((id) => committedTabIds.has(id))
        ) {
          return
        }
        // Selection follows the user across panes. The selected tab drives the
        // document title, the command session, and the toolbar actions, so a
        // selection left behind here points all three at the wrong pane.
        const selectedId = getSelectedTabId(newModel)
        retainShellTabs(
          new Set(getTabIdsFromModel(newModel)),
          selectedId ?? undefined,
        )
        if (
          selectedId &&
          selectedId !== activeTabId &&
          tabsRef.current.some((tab) => tab.id === selectedId)
        ) {
          selectShellTab(selectedId)
          markShellEngaged()
        }
        // Only a structural change earns a URL write. Selecting a tab or
        // dragging a splitter also changes the encoded model, and publishing
        // those would make Back walk through every layout interaction before
        // it reaches the route the user came from.
        const structure = encodeGridLayoutStructure(newModel)
        if (structure !== gridStructureRef.current) {
          gridStructureRef.current = structure
          const gridPath = `/g/${encodeGridLayout(newModel)}`
          // The model already holds this structure, so record the path as the
          // one in effect: the hash listener would otherwise decode the shell's
          // write back into a replacement model.
          gridPathRef.current = gridPath
          setAppPath(gridPath)
        }
        return
      }

      // Extract tab IDs and names from the model (paths come from tabs state)
      const modelTabs: { id: string; name: string }[] = []
      let newActiveId: string | null = null

      newModel.visitNodes((node) => {
        if (node.getType() === 'tab') {
          const tabNode = node as TabNode
          modelTabs.push({
            id: tabNode.getId(),
            name: tabNode.getName(),
          })
        }
        if (node.getType() === 'tabset') {
          const tabset = node as TabSetNode
          const selected = tabset.getSelectedNode()
          if (selected) {
            newActiveId = selected.getId()
          }
        }
      })
      const pendingLocalPath = pendingLocalHashIntentRef.current
      const suppressPendingPathFeedback =
        pendingLocalPath?.tabId === newActiveId &&
        pendingLocalPath.path === getAppPath()
      if (pendingLocalPath && pendingLocalPath.tabId !== newActiveId) {
        pendingLocalHashIntentRef.current = null
      }

      const modelTabIds = new Set(modelTabs.map((t) => t.id))
      retainShellTabs(modelTabIds, newActiveId ?? undefined)

      if (
        !suppressPendingPathFeedback &&
        newActiveId &&
        newActiveId !== activeTabId &&
        tabs.some((tab) => tab.id === newActiveId)
      ) {
        selectShellTab(newActiveId)
        markShellEngaged()
      }
    },
    [
      selectShellTab,
      retainShellTabs,
      markShellEngaged,
      activeTabId,
      tabs,
      setAppPath,
      getAppPath,
      environment.documentStorage,
      tabsRef,
    ],
  )

  // Custom icons for the close button
  const icons = useMemo(
    () => ({
      close: <LuX className="size-3" />,
    }),
    [],
  )

  const appendAndSelectTab = useCallback(
    (tab: ShellTab, tabsetId = 'shell-tabset') => {
      addShellTab(tab, {
        select: true,
        onCommitted: () =>
          addAndSelectShellModelTab(model, tabsetId, tab, 'shell-content'),
      })
    },
    [model, addShellTab],
  )

  const handleNewTabAtTab = useCallback(
    (tabId: string) => {
      const sourceTab = findShellTab(tabs, tabId)
      const tabsetId = getShellTabsetId(model, tabId) ?? 'shell-tabset'
      appendAndSelectTab(buildContextualShellTab(sourceTab?.path), tabsetId)
    },
    [tabs, model, appendAndSelectTab],
  )

  // Handle creating a new blank tab.
  // If the current tab is in a session (/u/{idx}/...), open the new tab to
  // that session's dashboard. Otherwise open the new tab to home.
  const handleNewTab = useCallback(() => {
    handleNewTabAtTab(activeTabId)
  }, [activeTabId, handleNewTabAtTab])

  // Handle popping out the current tab to a new browser tab
  const handlePopoutTab = useCallback(() => {
    const activeTab = findShellTab(tabs, activeTabId)
    if (!activeTab) return
    openShellTabInNewTab(activeTab.path, activeTab.id)
  }, [tabs, activeTabId])

  // Explicit Shell close removes the shared record, so local model pruning
  // follows.
  const handleCloseTab = useCallback(() => {
    if (tabs.length <= 1) return
    closeShellTab(activeTabId)
  }, [tabs.length, activeTabId, closeShellTab])

  const handleCloseTabById = useCallback(
    (tabId: string) => {
      if (tabs.length <= 1) return
      closeShellTab(tabId)
    },
    [tabs.length, closeShellTab],
  )

  // Handle duplicating a specific tab by ID
  const handleDuplicateTab = useCallback(
    (tabId: string) => {
      const tab = findShellTab(tabs, tabId)
      if (!tab) return

      const tabsetId = getShellTabsetId(model, tabId) ?? 'shell-tabset'
      appendAndSelectTab(cloneShellTab(tab), tabsetId)
    },
    [tabs, model, appendAndSelectTab],
  )

  const handleCloseOtherTabs = useCallback(
    (keepTabId: string) => {
      tabs.forEach((tab) => {
        if (tab.id !== keepTabId) closeShellTab(tab.id)
      })
    },
    [tabs, closeShellTab],
  )

  const handlePopoutTabById = useCallback(
    (tabId: string) => {
      const tab = findShellTab(tabs, tabId)
      if (!tab) return
      openShellTabInNewTab(tab.path, tab.id)
    },
    [tabs],
  )

  const handleExternalAppDrag = useCallback(
    (event: ReactDragEvent<HTMLElement>) =>
      buildShellExternalDrag(event, (draggedTabs, droppedNode) => {
        const [firstTab, ...remainingTabs] = draggedTabs
        if (!firstTab) return

        const droppedTabId = droppedNode?.getId()
        const droppedTab = droppedTabId ? model.getNodeById(droppedTabId) : null
        const tabsetId =
          droppedTabId && droppedTab
            ? (getShellTabsetId(model, droppedTabId) ?? 'shell-tabset')
            : 'shell-tabset'
        const activeTab =
          droppedTabId && droppedTab
            ? { ...firstTab, id: droppedTabId }
            : firstTab

        const commitFirst = () => {
          if (!droppedTab) {
            addAndSelectShellModelTab(
              model,
              tabsetId,
              activeTab,
              'shell-content',
            )
          }
          // A drop that created a split leaves the route on the grid URL.
          // Writing the dropped tab's own path there would collapse the split
          // the drop just made.
          if (!isGridMode()) setAppPath(activeTab.path)
          model.doAction(Actions.selectTab(activeTab.id))
          markShellEngaged()
        }
        addShellTab(activeTab, { select: true, onCommitted: commitFirst })

        for (const tab of remainingTabs) {
          addShellTab(tab, {
            onCommitted: () =>
              addShellModelTab(model, tabsetId, tab, 'shell-content'),
          })
        }
      }),
    [addShellTab, isGridMode, markShellEngaged, model, setAppPath],
  )

  const [contextMenu, setContextMenu] =
    useState<ShellTabContextMenuState | null>(null)

  // Handle right-click on a tab via FlexLayout's onContextMenu
  const handleContextMenu = useCallback(
    (node: TabNode | TabSetNode | BorderNode, event: React.MouseEvent) => {
      if (node.getType() !== 'tab') return
      event.preventDefault()
      setContextMenu({
        tabId: node.getId(),
        x: event.clientX,
        y: event.clientY,
      })
    },
    [],
  )

  // Render the tabset toolbar with an add button
  const onRenderTabSet = useCallback(
    (node: TabSetNode | BorderNode, renderValues: ITabSetRenderValues) => {
      if (node.getType() !== 'tabset') return
      // Keep phone actions in the fixed toolbar as the tab strip grows.
      const buttons = isPhoneShell
        ? renderValues.buttons
        : renderValues.stickyButtons
      if (isPhoneShell) {
        buttons.push(
          <button
            key="close-tab"
            type="button"
            className="flexlayout__tab_toolbar_button"
            onClick={handleCloseTab}
            title="Close tab"
            disabled={tabs.length <= 1}
          >
            <LuX className="size-2.5" />
          </button>,
        )
      }
      buttons.push(
        <button
          key="add-tab"
          type="button"
          className="flexlayout__tab_toolbar_button"
          onClick={handleNewTab}
          title="New tab"
        >
          <LuPlus className="size-3" />
        </button>,
        <button
          key="popout-tab"
          type="button"
          className="flexlayout__tab_toolbar_button"
          onClick={handlePopoutTab}
          title={popoutTabLabel}
        >
          <LuExternalLink className="size-3" />
        </button>,
      )
      if (!isPhoneShell && isTopRightTabSet(model, node)) {
        renderValues.buttons.push(<ShellHistoryButtons key="history" />)
      }
    },
    [
      handleCloseTab,
      handleNewTab,
      handlePopoutTab,
      isPhoneShell,
      model,
      tabs.length,
    ],
  )

  // Reference the menu bar to measure its width
  const menuBarRef = useRef<HTMLDivElement>(null)
  const containerRef = useRef<HTMLDivElement>(null)

  // Track the menu bar width (for the top-left strip's overlay clearance) and
  // the top-left tabset width (to collapse the menu when its container, not the
  // viewport, is too narrow). Re-found per model so splits re-target the
  // top-left strip. The observer catches splitter-drag and window resizes.
  useEffect(() => {
    const menuBar = menuBarRef.current
    const container = containerRef.current
    if (!menuBar || !container) return

    const topLeftStrip = findTopLeftStrip(container)

    const update = () => {
      container.style.setProperty(
        '--menu-bar-width',
        `${menuBar.offsetWidth}px`,
      )
      const width =
        topLeftStrip?.getBoundingClientRect().width ??
        container.getBoundingClientRect().width
      menuBar.dataset.menuCollapsed = String(width < MENU_COLLAPSE_WIDTH)
    }

    update()

    const observer = new ResizeObserver(update)
    observer.observe(menuBar)
    observer.observe(container)
    if (topLeftStrip) observer.observe(topLeftStrip)
    return () => observer.disconnect()
  }, [model])

  useCommand({
    commandId: 'spacewave.shell.split-right',
    label: 'Split Right',
    description: 'Show this tab beside the others',
    searchAliases: ['side by side', 'pane'],
    menuPath: 'View/Split Right',
    menuGroup: 20,
    menuOrder: 1,
    enabled: canSplitShellModelTab(model, activeTabId),
    handler: useCallback(
      () => splitShellModelTab(model, activeTabId),
      [model, activeTabId],
    ),
  })

  // Provide TabContext for command components in the shell overlay.
  const overlayTabContext = useMemo<TabContextValue>(
    () => ({
      tabId: activeTabId,
      addTab: noopAddTab,
      navigateTab: noopNavigateTab,
    }),
    [activeTabId],
  )

  return (
    <ShellTabStateProvider tabId={activeTabId}>
      <TabContextProvider value={overlayTabContext}>
        <div
          ref={containerRef}
          className="shell-flexlayout shell-flexlayout--with-menu flex flex-1 flex-col overflow-hidden"
        >
          <div ref={menuBarRef} className="shell-menu-bar-overlay">
            {children}
          </div>
          <OptimizedLayout
            model={model}
            renderTab={renderTab}
            onModelChange={handleModelChange}
            onContextMenu={handleContextMenu}
            onExternalDrag={handleExternalAppDrag}
            onRenderTab={onRenderTab}
            onRenderTabSet={onRenderTabSet}
            icons={icons}
          />
          <ShellTabContextMenu
            state={contextMenu}
            canCloseTabs={countShellModelTabs(model) > 1}
            canSplitTab={canSplitShellModelTab(model, contextMenu?.tabId)}
            onClose={() => setContextMenu(null)}
            onNewTab={handleNewTabAtTab}
            onRenameTab={startRenaming}
            onDuplicateTab={handleDuplicateTab}
            onSplitTab={(tabId) => splitShellModelTab(model, tabId)}
            onPopoutTab={handlePopoutTabById}
            onCloseOtherTabs={handleCloseOtherTabs}
            onCloseTab={handleCloseTabById}
          />
        </div>
      </TabContextProvider>
    </ShellTabStateProvider>
  )
}
