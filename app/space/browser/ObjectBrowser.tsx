import { useCallback, useMemo, useState } from 'react'

import { useOpenCommand } from '@s4wave/web/command/command-context.js'
import { RootContext } from '@s4wave/web/contexts/resource-contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { useObjectTypeMetadata } from '@s4wave/web/hooks/useObjectTypeMetadata.js'
import { useStateReducerAtom } from '@s4wave/web/state/persist.js'
import { nameTypeWith } from '@s4wave/web/object/relations/relations.js'
import { getObjectTypeIcon } from '@s4wave/web/space/object-tree.js'
import { toast } from '@s4wave/web/ui/toast.js'
import { useTreeState } from '@s4wave/web/ui/tree/TreeState.js'

import { applySpaceIndexPath } from '../space-settings.js'
import type { TypeIcon } from './BrowseTree.js'
import { browserReducer, initialBrowserState } from './object-browser.js'
import type { ObjectWrites } from './ObjectActionsMenu.js'
import { ObjectBrowserView } from './ObjectBrowserView.js'
import { useBrowserRead } from './useBrowserRead.js'

// ObjectBrowserProps are the props of ObjectBrowser.
export interface ObjectBrowserProps {
  // className sizes the browser in its host. It fills a flex column by
  // default; a host that scrolls gives it a height.
  className?: string
  // onOpened runs after an object opens in the Space's viewer, such as to
  // close the overlay the browser sits in so the opened object shows.
  onOpened?: () => void
}

/**
 * ObjectBrowser is the Space object browser: the Space's objects as a tree
 * by type or by key, and search. Opening an object opens its viewer, whose
 * object details show its relations. It reads through useBrowserRead and
 * draws through ObjectBrowserView, whose presses follow ObjectBrowser.tla. It
 * keeps each tree's expansion, so Back returns to the tree as it was left,
 * and its view and search, so reopening the browser shows the last search.
 */
export function ObjectBrowser({ className, onOpened }: ObjectBrowserProps) {
  const { spaceState, spaceWorldResource, objectKey } =
    SpaceContainerContext.useContext()
  const rootResource = RootContext.useContext()
  const metadataById = useObjectTypeMetadata(rootResource, spaceState.engineId)
  const nameType = useMemo(() => nameTypeWith(metadataById), [metadataById])
  const typeIcon = useMemo(
    (): TypeIcon => (typeId) => getObjectTypeIcon(typeId, metadataById),
    [metadataById],
  )
  const openCommand = useOpenCommand()
  // The view, search query and grouping persist in the state namespace with
  // the trees' expansion, so returning to the browser shows the last search.
  const [state, dispatch] = useStateReducerAtom(
    null,
    'object-browser',
    browserReducer,
    initialBrowserState,
  )
  const [writeSeq, setWriteSeq] = useState(0)
  const onMutated = useCallback(() => setWriteSeq((n) => n + 1), [])
  const typeTree = useTreeState(null, 'object-browser-types')
  const keyTree = useTreeState(null, 'object-browser-keys')
  const read = useBrowserRead(
    spaceWorldResource,
    state,
    { types: typeTree[0].expandedIds, keys: keyTree[0].expandedIds },
    metadataById,
    writeSeq,
  )
  const writes = useObjectWrites(onOpened, onMutated)

  return (
    <ObjectBrowserView
      className={className}
      state={state}
      screen={read.screen}
      data={read.data}
      error={read.error}
      nameType={nameType}
      typeIcon={typeIcon}
      trees={{ types: typeTree, keys: keyTree }}
      levelActions={read.levelActions}
      writes={writes}
      openKey={objectKey}
      onEvent={dispatch}
      onRetry={read.retry}
      onAdd={() => openCommand('spacewave.create-object')}
    />
  )
}

// useObjectWrites binds the row actions to the Space: its World, its index
// setting and the object open in the Space's viewer. onOpened follows a press
// that opens an object, and not a rename that moves the open one.
function useObjectWrites(
  onOpened?: () => void,
  onMutated?: () => void,
): ObjectWrites {
  const {
    spaceState,
    spaceWorld,
    canDeleteObjects,
    navigateToObjects,
    objectKey: openKey,
  } = SpaceContainerContext.useContext()
  const openCommand = useOpenCommand()
  const indexPath = spaceState.settings?.indexPath ?? ''

  return useMemo((): ObjectWrites => {
    const showObject = (objectKey: string) => navigateToObjects([objectKey])
    const setIndex = async (objectKey: string) => {
      await applySpaceIndexPath(spaceWorld, objectKey)
      toast.success(`The Space now opens to ${objectKey}`)
    }
    return {
      openViewer: (objectKey) => {
        showObject(objectKey)
        onOpened?.()
      },
      setIndex,
      // A rename moves the keys below the object too, so the index and the
      // open object follow it when they lie below.
      rename: async (objectKey, nextKey) => {
        const obj = await spaceWorld.renameObject(objectKey, nextKey, {
          descendants: true,
        })
        obj.release()
        const nextIndex = movedKey(indexPath, objectKey, nextKey)
        if (nextIndex !== indexPath) await setIndex(nextIndex)
        const nextOpen = movedKey(openKey ?? '', objectKey, nextKey)
        if (nextOpen !== (openKey ?? '')) showObject(nextOpen)
        onMutated?.()
      },
      remove: async (objectKey) => {
        await spaceWorld.deleteObject(objectKey)
        onMutated?.()
      },
      newObject: () => openCommand('spacewave.create-object'),
      canDelete: !!canDeleteObjects,
      indexPath,
    }
  }, [
    spaceWorld,
    navigateToObjects,
    indexPath,
    openKey,
    openCommand,
    canDeleteObjects,
    onOpened,
    onMutated,
  ])
}

import { movedKey } from './moved-key.js'
