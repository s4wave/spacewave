import {
  type DragEvent as ReactDragEvent,
  useCallback,
  useMemo,
  useState,
  useEffect,
  useRef,
} from 'react'
import {
  OptimizedLayout,
  Model,
  TabNode,
  TabSetNode,
  ITabRenderValues,
  ITabSetRenderValues,
  BorderNode,
  Actions,
} from '@aptre/flex-layout'
import { LuExternalLink, LuPlus } from 'react-icons/lu'

import { useNavigate, useParams } from '@s4wave/web/router/router-context.js'

import { ShellGridPanel } from './ShellGridPanel.js'
import { ShellTabCloseButton } from './ShellTabCloseButton.js'
import { ShellTabLabel } from './ShellTabLabel.js'
import { reconcileModelWithTabs } from './shell-grid-reconcile.js'
import { type OpenShellTabOptions } from './ShellTabContext.js'
import { useShellTabs } from './shell-tab-context.js'
import {
  addShellModelTab,
  addAndSelectShellModelTab,
  buildContextualShellTab,
  buildPathTab,
  cloneShellTab,
  countShellModelTabs,
  findShellTab,
  getShellTabsetId,
  canSplitShellModelTab,
  splitShellModelTab,
} from './shell-layout-tab-utils.js'
import { openShellTabInNewTab, popoutTabLabel } from './shell-popout.js'
import {
  ShellTabContextMenu,
  type ShellTabContextMenuState,
} from './ShellTabContextMenu.js'
import {
  decodeGridLayout,
  encodeGridLayout,
  encodeGridLayoutStructure,
  hasGridLayout,
  getSelectedTabId,
  getActiveTabsetId,
  applyLocalStateToModel,
  SHELL_GRID_BASE_MODEL,
  type DecodeResult,
} from './shell-grid-utils.js'
import { buildShellExternalDrag } from './shell-app-drag.js'

// useShellGridController owns the FlexLayout model, URL synchronization, and
// shared Shell Tab mutations for grid mode.
function useShellGridController() {
  const { layoutData } = useParams()
  const navigate = useNavigate()
  const {
    tabs,
    activeTabId,
    addShellTab,
    selectShellTab,
    retainShellTabs,
    closeShellTab,
    startRenaming,
    registerActiveTabsetPathOpener,
  } = useShellTabs()

  // Decode layout from URL: only on initial mount or when URL changes
  // externally
  const initialDecodeResult = useMemo((): DecodeResult | null => {
    if (!layoutData) return null
    const decoded = decodeGridLayout(layoutData, SHELL_GRID_BASE_MODEL)
    if (!decoded) return null
    return {
      model: reconcileModelWithTabs(decoded.model, tabs),
      localState: decoded.localState,
    }
  }, [layoutData, tabs])

  const initialModelResult = useMemo(() => {
    if (!initialDecodeResult) return null
    const m = Model.fromJson(initialDecodeResult.model)
    applyLocalStateToModel(m, initialDecodeResult.localState)
    return {
      model: m,
      structure: encodeGridLayoutStructure(m),
    }
  }, [initialDecodeResult])

  // Track the structural layout (without local state) to detect real changes
  const structureRef = useRef<string | null>(
    initialModelResult?.structure ?? null,
  )
  const decodedLayoutDataRef = useRef(layoutData)
  // Track if the controller has done initial setup
  const initializedRef = useRef(initialModelResult !== null)

  // Model state: initialized once from URL
  const [model, setModel] = useState<Model | null>(
    initialModelResult?.model ?? null,
  )

  // Handle URL changes from external sources (back/forward navigation)
  useEffect(() => {
    if (!initializedRef.current || !layoutData || !initialDecodeResult) return
    if (layoutData === decodedLayoutDataRef.current) return
    decodedLayoutDataRef.current = layoutData

    // Decode the new URL's structure to compare with the stored structure
    const newModel = Model.fromJson(initialDecodeResult.model)
    const newStructure = encodeGridLayoutStructure(newModel)

    // Only update the model if the structure changed (external navigation)
    if (newStructure !== structureRef.current) {
      applyLocalStateToModel(newModel, initialDecodeResult.localState)
      structureRef.current = newStructure
      setModel(newModel)
    }
  }, [layoutData, initialDecodeResult])

  // Handle invalid layout: redirect to home
  useEffect(() => {
    if (!layoutData || !model) {
      queueMicrotask(() => navigate({ path: '/', replace: true }))
    }
  }, [layoutData, model, navigate])

  useEffect(() => {
    if (!model || !hasGridLayout(model)) return

    const activeTab = findShellTab(tabs, activeTabId)
    if (!activeTab) return

    if (model.getNodeById(activeTab.id)) {
      if (getSelectedTabId(model) !== activeTab.id) {
        model.doAction(Actions.selectTab(activeTab.id))
      }
      return
    }

    const activeTabsetId = getActiveTabsetId(model)
    if (!activeTabsetId) return

    addAndSelectShellModelTab(model, activeTabsetId, activeTab, 'shell-panel')
    const newStructure = encodeGridLayoutStructure(model)
    if (newStructure !== structureRef.current) {
      structureRef.current = newStructure
      navigate({ path: `/g/${encodeGridLayout(model)}`, replace: true })
    }
  }, [activeTabId, model, navigate, tabs])

  // renderTab renders ShellGridPanel for each tab.
  const renderTab = useCallback(
    (node: TabNode) => <ShellGridPanel tabId={node.getId()} />,
    [],
  )

  // Handle model changes without replacing the mounted grid Layout.
  const handleModelChange = useCallback(
    (newModel: Model) => {
      setModel(newModel)

      // Sync tabs state with model: remove tabs that no longer exist in model
      const modelTabIds = new Set<string>()
      newModel.visitNodes((node) => {
        if (node.getType() === 'tab') {
          modelTabIds.add(node.getId())
        }
      })
      retainShellTabs(modelTabIds, getSelectedTabId(newModel) ?? undefined)

      // Check if the structure changed (beyond local state like tab selection)
      const newStructure = encodeGridLayoutStructure(newModel)
      if (newStructure !== structureRef.current) {
        structureRef.current = newStructure
        // Encode the model with local state for the URL (so refreshing
        // restores selection)
        const newLayoutData = encodeGridLayout(newModel)
        navigate({ path: `/g/${newLayoutData}`, replace: true })
      }
    },
    [navigate, retainShellTabs],
  )

  // Handle adding a new tab to the active tabset
  const handleAddTab = useCallback(() => {
    if (!model) return

    const activeTabsetId = getActiveTabsetId(model)
    if (!activeTabsetId) return

    // Create a new tab with the home path
    const newTab = buildPathTab('/')

    addShellTab(newTab, {
      select: true,
      onCommitted: () =>
        addAndSelectShellModelTab(model, activeTabsetId, newTab, 'shell-panel'),
    })
  }, [model, addShellTab])

  const handleAddTabAtTab = useCallback(
    (tabId: string) => {
      if (!model) return

      const tabsetId =
        getShellTabsetId(model, tabId) ?? getActiveTabsetId(model)
      if (!tabsetId) return

      const sourceTab = findShellTab(tabs, tabId)
      const newTab = buildContextualShellTab(sourceTab?.path)
      addShellTab(newTab, {
        select: true,
        onCommitted: () =>
          addAndSelectShellModelTab(model, tabsetId, newTab, 'shell-panel'),
      })
    },
    [model, tabs, addShellTab],
  )

  const openPathInGridTabset = useCallback(
    (path: string, options: OpenShellTabOptions = {}) => {
      if (!model) return null
      const select = options.select ?? true
      const existingTab = options.focusExisting
        ? tabs.find((tab) => tab.path === path && model.getNodeById(tab.id))
        : undefined

      if (existingTab) {
        if (select) {
          selectShellTab(existingTab.id)
          model.doAction(Actions.selectTab(existingTab.id))
        }
        return existingTab.id
      }

      const activeTabsetId = getActiveTabsetId(model)
      if (!activeTabsetId) return null
      const newTab = buildPathTab(path)
      addShellTab(newTab, {
        afterTabId: options.afterTabId,
        select,
        onCommitted: () => {
          if (select) {
            addAndSelectShellModelTab(
              model,
              activeTabsetId,
              newTab,
              'shell-panel',
            )
          } else {
            addShellModelTab(model, activeTabsetId, newTab, 'shell-panel')
          }
        },
      })
      return newTab.id
    },
    [addShellTab, model, selectShellTab, tabs],
  )

  useEffect(
    () => registerActiveTabsetPathOpener(openPathInGridTabset),
    [openPathInGridTabset, registerActiveTabsetPathOpener],
  )

  // Explicit Shell close removes the shared record, so the local model then
  // prunes it through the shared snapshot projection.
  const handleCloseTab = useCallback(
    (tabId: string) => {
      if (!model) return
      let tabCount = 0
      model.visitNodes((node) => {
        if (node.getType() === 'tab') tabCount++
      })
      if (tabCount <= 1) return
      closeShellTab(tabId)
    },
    [model, closeShellTab],
  )

  const handlePopoutTab = useCallback(
    (tabId: string) => {
      const tab = findShellTab(tabs, tabId)
      if (!tab) return
      openShellTabInNewTab(tab.path, tab.id)
    },
    [tabs],
  )

  const handleDuplicateTab = useCallback(
    (tabId: string) => {
      if (!model) return

      const tab = findShellTab(tabs, tabId)
      if (!tab) return

      const tabsetId =
        getShellTabsetId(model, tabId) ?? getActiveTabsetId(model)
      if (!tabsetId) return

      const nextTab = cloneShellTab(tab)
      addShellTab(nextTab, {
        select: true,
        onCommitted: () =>
          addAndSelectShellModelTab(model, tabsetId, nextTab, 'shell-panel'),
      })
    },
    [model, tabs, addShellTab],
  )

  const handleCloseOtherTabs = useCallback(
    (keepTabId: string) => {
      tabs.forEach((tab) => {
        if (tab.id !== keepTabId) closeShellTab(tab.id)
      })
    },
    [tabs, closeShellTab],
  )

  // Render the tab with its name from global state, supporting inline rename.
  const onRenderTab = useCallback(
    (node: TabNode, renderValues: ITabRenderValues) => {
      const tabId = node.getId()
      const tab = findShellTab(tabs, tabId)
      if (tab) {
        renderValues.content = <ShellTabLabel tab={tab} />
        if (tabs.length > 1) {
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
    [tabs, closeShellTab],
  )

  // Render the tabset toolbar with add/close buttons
  const onRenderTabSet = useCallback(
    (node: TabSetNode | BorderNode, renderValues: ITabSetRenderValues) => {
      if (node.getType() !== 'tabset') return

      const tabset = node as TabSetNode
      const selectedNode = tabset.getSelectedNode()
      const selectedTabId = selectedNode?.getId()

      renderValues.stickyButtons.push(
        <button
          type="button"
          key="add-tab"
          className="flexlayout__tab_toolbar_button"
          onClick={handleAddTab}
          title="New tab"
        >
          <LuPlus className="size-3" />
        </button>,
        <button
          type="button"
          key="popout-tab"
          className="flexlayout__tab_toolbar_button"
          onClick={() => selectedTabId && handlePopoutTab(selectedTabId)}
          title={popoutTabLabel}
        >
          <LuExternalLink className="size-3" />
        </button>,
      )
    },
    [handleAddTab, handlePopoutTab],
  )

  const [contextMenu, setContextMenu] =
    useState<ShellTabContextMenuState | null>(null)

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

  const handleExternalAppDrag = useCallback(
    (event: ReactDragEvent<HTMLElement>) =>
      buildShellExternalDrag(event, (draggedTabs, droppedNode) => {
        if (!model || draggedTabs.length === 0) return

        const droppedTabId = droppedNode?.getId()
        const droppedTab = droppedTabId ? model.getNodeById(droppedTabId) : null
        const droppedTabsetId =
          droppedTabId && droppedTab
            ? getShellTabsetId(model, droppedTabId)
            : null
        const tabsetId = droppedTabsetId ?? getActiveTabsetId(model)
        if (!tabsetId) return

        const [firstTab, ...remainingTabs] = draggedTabs
        const activeTab =
          droppedTabId && droppedTab
            ? { ...firstTab, id: droppedTabId }
            : firstTab

        const commitActiveTab = () => {
          if (!droppedTab) {
            addShellModelTab(model, tabsetId, activeTab, 'shell-panel')
          }
          selectShellTab(activeTab.id)
          model.doAction(Actions.selectTab(activeTab.id))
        }
        addShellTab(activeTab, {
          select: true,
          onCommitted: commitActiveTab,
        })

        for (const tab of remainingTabs) {
          addShellTab(tab, {
            onCommitted: () =>
              addShellModelTab(model, tabsetId, tab, 'shell-panel'),
          })
        }
      }),
    [addShellTab, model, selectShellTab],
  )

  return {
    contextMenu,
    handleAddTabAtTab,
    handleCloseOtherTabs,
    handleCloseTab,
    handleContextMenu,
    handleDuplicateTab,
    handleExternalAppDrag,
    handleModelChange,
    handlePopoutTab,
    model,
    onRenderTab,
    onRenderTabSet,
    renderTab,
    setContextMenu,
    startRenaming,
  }
}

// ShellGridLayout renders the shell in grid mode.
// It decodes layout from the URL and renders FlexLayout with shell styling.
export function ShellGridLayout() {
  const {
    contextMenu,
    handleAddTabAtTab,
    handleCloseOtherTabs,
    handleCloseTab,
    handleContextMenu,
    handleDuplicateTab,
    handleExternalAppDrag,
    handleModelChange,
    handlePopoutTab,
    model,
    onRenderTab,
    onRenderTabSet,
    renderTab,
    setContextMenu,
    startRenaming,
  } = useShellGridController()

  if (!model) {
    return null
  }

  return (
    <div className="shell-flexlayout bg-editor-border flex flex-1 flex-col gap-1 overflow-hidden p-1">
      <OptimizedLayout
        model={model}
        renderTab={renderTab}
        onModelChange={handleModelChange}
        onContextMenu={handleContextMenu}
        onExternalDrag={handleExternalAppDrag}
        onRenderTab={onRenderTab}
        onRenderTabSet={onRenderTabSet}
      />
      <ShellTabContextMenu
        state={contextMenu}
        canSplitTab={
          !!model && canSplitShellModelTab(model, contextMenu?.tabId)
        }
        canCloseTabs={countShellModelTabs(model) > 1}
        onClose={() => setContextMenu(null)}
        onNewTab={handleAddTabAtTab}
        onRenameTab={startRenaming}
        onDuplicateTab={handleDuplicateTab}
        onSplitTab={(tabId) => model && splitShellModelTab(model, tabId)}
        onPopoutTab={handlePopoutTab}
        onCloseOtherTabs={handleCloseOtherTabs}
        onCloseTab={handleCloseTab}
      />
    </div>
  )
}
