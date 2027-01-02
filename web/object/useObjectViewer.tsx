import { useMemo, useCallback, useEffect, useState } from 'react'
import type React from 'react'
import { useCommand } from '@s4wave/web/command/useCommand.js'
import { useIsTabActive } from '@s4wave/web/contexts/tab-active-context.js'

import {
  useResource,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import type { IObjectState } from '@s4wave/sdk/world/object-state.js'
import type { ObjectInfo } from './object.pb.js'
import { useObjectViewerSetup } from './useObjectViewerSetup.js'
import { useStateAtom, useStateNamespace } from '@s4wave/web/state/state.js'
import {
  useAllViewers,
  getViewersForType,
} from '@s4wave/web/hooks/viewer-registry.js'
import { RootContext } from '@s4wave/web/contexts/resource-contexts.js'
import { useDocumentTitle } from '@s4wave/web/title/document-title-context.js'
import { useDocumentTitleFocus } from '@s4wave/web/title/DocumentTitleFocusContext.js'
import type { ObjectViewerComponent } from './object.js'
import type { ObjectViewerContextValue } from './ObjectViewerContext.js'
import { BottomBarItem } from '@s4wave/web/frame/bottom-bar-item.js'
import { ComponentSelector } from './ComponentSelector.js'
import { ObjectViewerDetails } from './ObjectViewerDetails.js'
import {
  useIsLastBottomBarItem,
  useBottomBarSetOpenMenu,
} from '@s4wave/web/frame/bottom-bar-context.js'
import type { BottomBarContextMenuItem } from '@s4wave/web/frame/bottom-bar-context.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import {
  deriveObjectTabTitle,
  hasOpaqueObjectKeyLeaf,
  normalizeObjectTitle,
} from '@s4wave/web/space/object-tree.js'
import { createSpaceObjectNavigationActions } from '@s4wave/web/space/space-object-navigation-actions.js'
import { useTabContext } from './tab-context.js'
import {
  hasObjectViewerSwitchOwner,
  switchObjectAtViewerPosition,
} from './object-viewer-space-actions.js'
import { FSNodeTypeID } from '@go/github.com/s4wave/spacewave/db/unixfs/block/fstree_typeid.pb.js'

// UseObjectViewerProps are the props for the useObjectViewer hook.
export interface UseObjectViewerProps {
  objectInfo: ObjectInfo
  worldState: Resource<IWorldState>
  bottomBarId?: string
  stateNamespace?: string[]
  exportUrl?: string
  preferredComponentID?: string
}

// UseObjectViewerResult is the return type of the useObjectViewer hook.
export interface UseObjectViewerResult {
  objectState: Resource<IObjectState | null>
  typeID: string | undefined
  rootRef: string | undefined
  objectKey: string | undefined
  visibleComponents: ObjectViewerComponent[]
  selectedComponent: ObjectViewerComponent | undefined
  missingComponentID: string | undefined
  onSelectComponent: (c: ObjectViewerComponent) => void
  viewerContextValue: ObjectViewerContextValue
  buttonRender: (
    selected: boolean,
    onClick: () => void,
    className?: string,
  ) => React.ReactNode
  overlayContent: React.ReactNode | undefined
  contextMenuItems: readonly BottomBarContextMenuItem[] | undefined
  contextMenuLabel: string
}

export interface ObjectViewerSelection {
  selectedComponent: ObjectViewerComponent | undefined
  missingComponentID: string | undefined
}

export const debugViewerComponentID = 'spacewave.debug.viewer'

export function isDebugViewerComponent(
  component: ObjectViewerComponent | undefined,
): boolean {
  return component?.componentID === debugViewerComponentID
}

export function shouldHoldDebugViewerFallback(
  typeID: string | undefined,
  selectedComponent: ObjectViewerComponent | undefined,
  selectedComponentID: string | undefined,
  preferredComponentID: string | undefined,
): boolean {
  if (!typeID) return false
  if (!isDebugViewerComponent(selectedComponent)) return false
  return (
    selectedComponentID !== debugViewerComponentID &&
    preferredComponentID !== debugViewerComponentID
  )
}

export function resolveObjectViewerSelection(
  visibleComponents: ObjectViewerComponent[],
  selectedComponentID: string | undefined,
  preferredComponentID: string | undefined,
): ObjectViewerSelection {
  if (visibleComponents.length === 0) {
    return {
      selectedComponent: undefined,
      missingComponentID: selectedComponentID ?? preferredComponentID,
    }
  }

  const requestedComponentID = selectedComponentID ?? preferredComponentID
  if (requestedComponentID) {
    const found = visibleComponents.find(
      (component) => component.componentID === requestedComponentID,
    )
    if (found) {
      return { selectedComponent: found, missingComponentID: undefined }
    }
    return {
      selectedComponent: defaultComponent(visibleComponents),
      missingComponentID: requestedComponentID,
    }
  }

  return {
    selectedComponent: defaultComponent(visibleComponents),
    missingComponentID: undefined,
  }
}

// defaultComponent returns the first component that declares itself its
// type's default component, or else the first component.
function defaultComponent(
  visibleComponents: ObjectViewerComponent[],
): ObjectViewerComponent | undefined {
  return (
    visibleComponents.find((component) => component.defaultForType) ??
    visibleComponents[0]
  )
}

export function getDefaultStateNamespace(
  objectInfo: ObjectInfo,
  objectKey: string | undefined,
  stateNamespace: string[] | undefined,
): string[] {
  if (stateNamespace) {
    return stateNamespace
  }
  if (objectInfo?.info?.case === 'unixfsObjectInfo') {
    const unixfsId = objectInfo.info.value.unixfsId || 'none'
    const unixfsPath = objectInfo.info.value.path || '/'
    return ['objectViewer', 'unixfs', unixfsId, unixfsPath]
  }
  return ['objectViewer', objectKey ?? 'none']
}

type SpaceContext = ReturnType<typeof SpaceContainerContext.useContextSafe>

// useViewerSource resolves the type, state, and viewers of an object. World
// objects use the standard setup hook and unixfs objects resolve directly.
function useViewerSource(
  objectInfo: ObjectInfo,
  worldState: Resource<IWorldState>,
  spaceContext: SpaceContext,
) {
  const infoCase = objectInfo?.info?.case
  const worldObjectKey =
    infoCase === 'worldObjectInfo'
      ? (objectInfo.info?.value as { objectKey?: string })?.objectKey
      : undefined
  const worldObjectType =
    infoCase === 'worldObjectInfo'
      ? (objectInfo.info?.value as { objectType?: string })?.objectType ||
        undefined
      : undefined

  const worldSetup = useObjectViewerSetup(
    worldState,
    worldObjectKey || undefined,
    {
      typeIDHint: worldObjectType,
    },
  )

  const isUnixfs = infoCase === 'unixfsObjectInfo'
  const rootResource = RootContext.useContext()
  const allViewers = useAllViewers(
    rootResource,
    spaceContext?.spaceState.engineId,
  )
  const unixfsComponents = useMemo(() => {
    if (!isUnixfs) return []
    return getViewersForType(FSNodeTypeID, allViewers)
  }, [isUnixfs, allViewers])

  return {
    isUnixfs,
    typeID: isUnixfs ? FSNodeTypeID : worldSetup.typeID,
    objectState: worldSetup.objectState,
    rootRef: isUnixfs ? undefined : worldSetup.rootRef,
    visibleComponents: isUnixfs
      ? unixfsComponents
      : worldSetup.visibleComponents,
    objectKey: isUnixfs ? undefined : worldObjectKey,
  }
}

interface ViewerSelectionOptions {
  objectInfo: ObjectInfo
  objectKey: string | undefined
  stateNamespace: string[] | undefined
  visibleComponents: ObjectViewerComponent[]
  typeID: string | undefined
  preferredComponentID: string | undefined
}

// useViewerSelection resolves the selected viewer component, persisting the
// user's choice in the state namespace.
function useViewerSelection({
  objectInfo,
  objectKey,
  stateNamespace,
  visibleComponents,
  typeID,
  preferredComponentID,
}: ViewerSelectionOptions) {
  const defaultNs = useMemo(
    () => getDefaultStateNamespace(objectInfo, objectKey, stateNamespace),
    [objectInfo, objectKey, stateNamespace],
  )
  const namespace = useStateNamespace(defaultNs)

  const [selectedComponentID, setSelectedComponentID] = useStateAtom<
    string | undefined
  >(namespace, 'selectedComponentID', undefined)

  const { selectedComponent, missingComponentID } = useMemo(() => {
    const selection = resolveObjectViewerSelection(
      visibleComponents,
      selectedComponentID,
      preferredComponentID,
    )
    if (
      shouldHoldDebugViewerFallback(
        typeID,
        selection.selectedComponent,
        selectedComponentID,
        preferredComponentID,
      )
    ) {
      return {
        selectedComponent: undefined,
        missingComponentID: selection.missingComponentID ?? typeID,
      }
    }
    return selection
  }, [visibleComponents, selectedComponentID, preferredComponentID, typeID])

  const handleSelectComponent = useCallback(
    (component: ObjectViewerComponent) => {
      setSelectedComponentID(component.componentID)
    },
    [setSelectedComponentID],
  )

  const viewerContextValue = useMemo(
    () => ({
      visibleComponents,
      selectedComponent,
      onSelectComponent: handleSelectComponent,
    }),
    [visibleComponents, selectedComponent, handleSelectComponent],
  )

  return {
    selectedComponent,
    missingComponentID,
    handleSelectComponent,
    viewerContextValue,
  }
}

// useDeclaredTitle reads the title the object's type declares for it, such as
// a Brief's session title, or empty when it declares none. It reads again
// only when the object's root changes, since only a new body can change the
// title, so a busy World costs no read per revision.
function useDeclaredTitle(
  worldState: Resource<IWorldState>,
  objectKey: string | undefined,
  rootRef: string | undefined,
): string {
  const declared = useResource(
    worldState,
    async (world, signal) => {
      if (!objectKey) return ''
      const [md] = await world.getObjectMetadataBatch([objectKey], signal, true)
      return normalizeObjectTitle(md?.declaration?.title)
    },
    [objectKey, rootRef],
  )
  return declared.value ?? ''
}

// useObjectNameReport holds the stored name the viewer reports for objectKey,
// reports that name, the declared title, or a loaded opaque-ID fallback to the
// tab, and drops any name reported for an earlier object.
function useObjectNameReport(
  objectKey: string | undefined,
  declaredTitle: string,
  fallbackTabTitle: string,
  shouldReportFallback: boolean,
) {
  // Track the latest viewer-reported name scoped to the current objectKey.
  const [report, setReport] = useState<{ objectKey?: string; name: string }>({
    name: '',
  })
  const reportedName = report.objectKey === objectKey ? report.name : ''
  const setObjectName = useCallback(
    (name: string) => setReport({ objectKey, name }),
    [objectKey],
  )

  // Report explicit titles immediately, or a type fallback once opaque-ID metadata loads.
  const explicitName =
    normalizeObjectTitle(reportedName) || normalizeObjectTitle(declaredTitle)
  const resolvedTabName =
    explicitName || (shouldReportFallback ? fallbackTabTitle : '')
  const nameTab = useTabContext()?.nameTab
  useEffect(() => {
    if (objectKey && resolvedTabName) nameTab?.(objectKey, resolvedTabName)
  }, [nameTab, objectKey, resolvedTabName])

  return { displayTitle: explicitName || fallbackTabTitle, setObjectName }
}

// useViewerTitle sets the document title while the viewer's tab is active.
function useViewerTitle(
  spaceContext: SpaceContext,
  objectKey: string | undefined,
  objectTitle: string,
  visibleComponents: ObjectViewerComponent[],
  selectedComponent: ObjectViewerComponent | undefined,
) {
  const tabContext = useTabContext()
  const isTabActive = useIsTabActive()
  const focusedTabId = useDocumentTitleFocus()
  const isTopLevelObject = !!objectKey && spaceContext?.objectKey === objectKey
  const isFocusedLayoutTab =
    tabContext?.isObjectLayout === true &&
    !!tabContext.tabId &&
    tabContext.tabId === focusedTabId
  const viewTitle =
    visibleComponents.length > 1 && selectedComponent?.name
      ? `${objectTitle} · ${selectedComponent.name}`
      : objectTitle

  useDocumentTitle(
    { view: viewTitle, space: spaceContext?.spaceName ?? 'Space' },
    {
      active: isTabActive && (isTopLevelObject || isFocusedLayoutTab),
      priority: isFocusedLayoutTab ? 30 : 20,
    },
  )
}

// objectExportURL returns the export URL of an object, when it has one.
function objectExportURL(
  exportUrl: string | undefined,
  objectKey: string | undefined,
): string | undefined {
  if (!exportUrl || !objectKey) return undefined
  return `${exportUrl}/-/${encodeURIComponent(objectKey)}`
}

// useExportCommand registers the Export Object command, active while a world
// object with an export URL is shown in the active tab.
function useExportCommand(objectExportUrl: string | undefined) {
  const isTabActive = useIsTabActive()

  useCommand({
    commandId: 'spacewave.file.export-object',
    label: 'Export Object',
    description: 'Download object contents',
    menuPath: 'File/Export Object',
    menuGroup: 30,
    menuOrder: 3,
    active: isTabActive && !!objectExportUrl,
    handler: useCallback(() => {
      if (!objectExportUrl) return
      const a = document.createElement('a')
      a.href = objectExportUrl
      a.download = ''
      document.body.appendChild(a)
      a.click()
      document.body.removeChild(a)
    }, [objectExportUrl]),
  })
}

// barComponentLabel names the selected viewer component, or the type when no
// viewer is selected, for the bottom bar. It is null when there is nothing to
// name.
function barComponentLabel(
  selectedComponent: ObjectViewerComponent | undefined,
  typeID: string | undefined,
): string | null {
  if (selectedComponent) return selectedComponent.name
  if (typeID) return `Type: ${typeID}`
  return null
}

const barLabelDivider = <div className="bg-border mx-2 h-3 w-px" />

interface ViewerButtonOptions {
  barId: string
  // title names the object; objectKey, when set, is its full key, shown on
  // hover since the title is a short form of it.
  title: string
  objectKey: string | undefined
  typeID: string | undefined
  visibleComponents: ObjectViewerComponent[]
  selectedComponent: ObjectViewerComponent | undefined
  onSelectComponent: (component: ObjectViewerComponent) => void
}

// useViewerButton renders the bottom bar button of the viewer.
function useViewerButton({
  barId,
  title,
  objectKey,
  typeID,
  visibleComponents,
  selectedComponent,
  onSelectComponent,
}: ViewerButtonOptions) {
  const isLastItem = useIsLastBottomBarItem(barId)
  const [selectorOpen, setSelectorOpen] = useState(false)
  const buttonRender = useCallback(
    (selected: boolean, onClick: () => void, className?: string) => {
      const label =
        selected || isLastItem
          ? barComponentLabel(selectedComponent, typeID)
          : null
      const text = (
        <div className="text-muted-foreground truncate text-xs">{label}</div>
      )
      // The selector is a button, so it sits beside the item's button.
      const selector =
        label !== null && selectedComponent && visibleComponents.length > 1 ? (
          <div className="flex min-w-0 items-center">
            {barLabelDivider}
            <ComponentSelector
              open={selectorOpen}
              onOpenChange={setSelectorOpen}
              components={visibleComponents}
              selectedComponent={selectedComponent}
              onSelectComponent={onSelectComponent}
            >
              {text}
            </ComponentSelector>
          </div>
        ) : undefined

      return (
        <BottomBarItem
          selected={selected}
          onClick={onClick}
          className={className}
          trailing={selector}
        >
          <div
            className="max-w-56 min-w-0 flex-shrink flex-grow truncate"
            title={objectKey && objectKey !== title ? objectKey : undefined}
          >
            {title}
          </div>
          {label !== null && !selector && (
            <>
              {barLabelDivider}
              {text}
            </>
          )}
        </BottomBarItem>
      )
    },
    [
      title,
      objectKey,
      isLastItem,
      selectedComponent,
      selectorOpen,
      visibleComponents,
      onSelectComponent,
      typeID,
    ],
  )

  return buttonRender
}

interface ViewerOverlayOptions {
  spaceContext: SpaceContext
  // world is the World holding a World object, whose relations the details
  // show; absent for a UnixFS object.
  world: Resource<IWorldState> | undefined
  objectKey: string | undefined
  typeID: string | undefined
  rootRef: string | undefined
  objectExportUrl: string | undefined
  visibleComponents: ObjectViewerComponent[]
  selectedComponent: ObjectViewerComponent | undefined
  missingComponentID: string | undefined
  onSelectComponent: (component: ObjectViewerComponent) => void
}

// useViewerOverlay renders the object details overlay.
function useViewerOverlay({
  spaceContext,
  world,
  objectKey,
  typeID,
  rootRef,
  objectExportUrl,
  visibleComponents,
  selectedComponent,
  missingComponentID,
  onSelectComponent,
}: ViewerOverlayOptions) {
  const setOpenMenu = useBottomBarSetOpenMenu()

  const handleCloseDetails = useCallback(() => {
    setOpenMenu?.('')
  }, [setOpenMenu])

  const handleDeleteObject = useCallback(async () => {
    if (!objectKey || !spaceContext?.canDeleteObjects) return
    await spaceContext.spaceWorld.deleteObject(objectKey)
    setOpenMenu?.('')
    spaceContext.navigateToRoot()
  }, [objectKey, setOpenMenu, spaceContext])

  const navigateToObjects = spaceContext?.navigateToObjects
  const handleOpenObject = useMemo(
    () =>
      navigateToObjects
        ? (relatedKey: string) => navigateToObjects([relatedKey])
        : undefined,
    [navigateToObjects],
  )

  const overlayContent = useMemo(
    () =>
      typeID && objectKey ? (
        <ObjectViewerDetails
          key={selectedComponent?.componentID}
          objectKey={objectKey}
          typeID={typeID}
          rootRef={rootRef ?? ''}
          exportUrl={objectExportUrl}
          availableComponents={visibleComponents}
          selectedComponent={selectedComponent}
          missingComponentID={missingComponentID}
          onComponentSelect={onSelectComponent}
          onCloseClick={handleCloseDetails}
          onDeleteConfirm={
            spaceContext?.canDeleteObjects ? handleDeleteObject : undefined
          }
          world={world}
          onOpenObject={handleOpenObject}
          canWrite={!!spaceContext?.canDeleteObjects}
        />
      ) : undefined,
    [
      typeID,
      objectKey,
      rootRef,
      objectExportUrl,
      visibleComponents,
      selectedComponent,
      missingComponentID,
      onSelectComponent,
      handleCloseDetails,
      handleDeleteObject,
      spaceContext?.canDeleteObjects,
      world,
      handleOpenObject,
    ],
  )

  return overlayContent
}

// useViewerContextMenu builds the bottom bar context menu that navigates
// between the objects of the space.
function useViewerContextMenu(
  spaceContext: SpaceContext,
  objectKey: string | undefined,
  title: string,
  hasDetails: boolean,
) {
  const tabContext = useTabContext()
  const loadedSpaceObjectTargets = spaceContext?.spaceObjectTargets?.targets
  const spaceObjectTargets = useMemo(
    () => loadedSpaceObjectTargets ?? [],
    [loadedSpaceObjectTargets],
  )
  const moreSpaceObjectTargets = !!spaceContext?.spaceObjectTargets?.more
  const handleOpenObject = useCallback(
    (target: { objectKey: string }) => {
      spaceContext?.navigateToObjects([target.objectKey])
    },
    [spaceContext],
  )
  const replaceTab =
    tabContext?.isObjectLayout === true ? tabContext.replaceTab : undefined
  const tabId = tabContext?.isObjectLayout === true ? tabContext.tabId : ''
  const positionOwner = useMemo(
    () => ({
      tabId,
      replaceTab,
      switchObjectAtCurrentPosition:
        spaceContext?.switchObjectAtCurrentPosition,
    }),
    [tabId, replaceTab, spaceContext?.switchObjectAtCurrentPosition],
  )
  const handleSwitchObjectHere = useCallback(
    (target: (typeof spaceObjectTargets)[number]) =>
      switchObjectAtViewerPosition(target, positionOwner),
    [positionOwner],
  )

  const contextMenuItems = useMemo(
    () =>
      createSpaceObjectNavigationActions({
        targets: spaceObjectTargets,
        moreTargets: moreSpaceObjectTargets,
        currentObjectKey: objectKey,
        openDetails: hasDetails ? () => {} : undefined,
        openObject: spaceContext?.navigateToObjects
          ? handleOpenObject
          : undefined,
        switchObjectHere: hasObjectViewerSwitchOwner(positionOwner)
          ? handleSwitchObjectHere
          : undefined,
      }),
    [
      spaceObjectTargets,
      moreSpaceObjectTargets,
      objectKey,
      hasDetails,
      spaceContext?.navigateToObjects,
      handleOpenObject,
      positionOwner,
      handleSwitchObjectHere,
    ],
  )
  return {
    contextMenuItems,
    contextMenuLabel: `${title} actions`,
  }
}

// useObjectViewer extracts all object viewer state logic for both world and
// unixfs objects. Shared by ObjectViewer across all embedding contexts.
export function useObjectViewer({
  objectInfo,
  worldState,
  bottomBarId,
  stateNamespace,
  exportUrl,
  preferredComponentID,
}: UseObjectViewerProps): UseObjectViewerResult {
  const spaceContext = SpaceContainerContext.useContextSafe()
  const source = useViewerSource(objectInfo, worldState, spaceContext)
  const { typeID, rootRef, objectKey, visibleComponents } = source
  const selection = useViewerSelection({
    objectInfo,
    objectKey,
    stateNamespace,
    visibleComponents,
    typeID,
    preferredComponentID,
  })
  const { selectedComponent, missingComponentID } = selection
  const onSelectComponent = selection.handleSelectComponent
  const objectExportUrl = objectExportURL(exportUrl, objectKey)

  const declaredTitle = useDeclaredTitle(
    worldState,
    source.isUnixfs ? undefined : objectKey,
    rootRef,
  )
  const viewerName =
    selectedComponent && !isDebugViewerComponent(selectedComponent)
      ? selectedComponent.name
      : undefined
  const fallbackTabTitle = deriveObjectTabTitle({
    objectKey,
    typeId: typeID,
    metadataById: spaceContext?.objectTypeMetadataById,
    viewerName,
    isUnixfs: source.isUnixfs,
  })
  const shouldReportFallback =
    !!objectKey &&
    hasOpaqueObjectKeyLeaf(objectKey, typeID ?? '') &&
    (!!typeID || !!viewerName)
  const { displayTitle, setObjectName } = useObjectNameReport(
    objectKey,
    declaredTitle,
    fallbackTabTitle,
    shouldReportFallback,
  )
  const viewerContextValue = useMemo(
    () => ({ ...selection.viewerContextValue, setObjectName }),
    [selection.viewerContextValue, setObjectName],
  )
  useViewerTitle(
    spaceContext,
    objectKey,
    displayTitle,
    visibleComponents,
    selectedComponent,
  )
  useExportCommand(objectExportUrl)
  const buttonRender = useViewerButton({
    barId: bottomBarId ?? 'objectViewer',
    title: displayTitle,
    objectKey,
    typeID,
    visibleComponents,
    selectedComponent,
    onSelectComponent,
  })
  const overlayContent = useViewerOverlay({
    spaceContext,
    world: source.isUnixfs ? undefined : worldState,
    objectKey,
    typeID,
    rootRef,
    objectExportUrl,
    visibleComponents,
    selectedComponent,
    missingComponentID,
    onSelectComponent,
  })
  const contextMenu = useViewerContextMenu(
    spaceContext,
    objectKey,
    displayTitle,
    !!overlayContent,
  )

  return {
    objectState: source.objectState,
    typeID,
    rootRef,
    objectKey,
    visibleComponents,
    selectedComponent,
    missingComponentID,
    onSelectComponent,
    viewerContextValue,
    buttonRender,
    overlayContent,
    ...contextMenu,
  }
}
