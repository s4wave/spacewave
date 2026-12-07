import { useMemo, useReducer } from 'react'

import { useOpenCommand } from '@s4wave/web/command/CommandContext.js'
import { RootContext } from '@s4wave/web/contexts/contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/SpaceContainerContext.js'
import { useObjectTypeMetadata } from '@s4wave/web/hooks/useObjectTypeMetadata.js'
import { getObjectTypeIcon } from '@s4wave/web/space/object-tree.js'
import { toast } from '@s4wave/web/ui/toaster.js'
import { useTreeState } from '@s4wave/web/ui/tree/TreeState.js'

import { applySpaceIndexPath } from '../space-settings.js'
import type { TypeIcon } from './BrowseTree.js'
import {
  browserReducer,
  initialBrowserState,
  nameTypeWith,
} from './object-browser.js'
import type { ObjectWrites } from './ObjectActionsMenu.js'
import { ObjectBrowserView } from './ObjectBrowserView.js'
import { useBrowserRead } from './useBrowserRead.js'

// ObjectBrowserProps are the props of ObjectBrowser.
export interface ObjectBrowserProps {
  // className sizes the browser in its host. It fills a flex column by
  // default; a host that scrolls gives it a height.
  className?: string
}

/**
 * ObjectBrowser is the Space object browser: the Space's objects as a tree
 * by type or by key, search, and an object's relations as a graph or a list.
 * It reads through useBrowserRead and draws through ObjectBrowserView, whose
 * presses follow ObjectBrowser.tla. It keeps each tree's expansion, so Back
 * returns to the tree as it was left.
 */
export function ObjectBrowser({ className }: ObjectBrowserProps) {
  const { spaceState, spaceWorldResource } = SpaceContainerContext.useContext()
  const rootResource = RootContext.useContext()
  const metadataById = useObjectTypeMetadata(rootResource, spaceState.engineId)
  const nameType = useMemo(() => nameTypeWith(metadataById), [metadataById])
  const typeIcon = useMemo(
    (): TypeIcon => (typeId) => getObjectTypeIcon(typeId, metadataById),
    [metadataById],
  )
  const openCommand = useOpenCommand()
  const [state, dispatch] = useReducer(browserReducer, initialBrowserState)
  const typeTree = useTreeState(null, 'object-browser-types')
  const keyTree = useTreeState(null, 'object-browser-keys')
  const read = useBrowserRead(
    spaceWorldResource,
    state,
    { types: typeTree[0].expandedIds, keys: keyTree[0].expandedIds },
    metadataById,
  )
  const writes = useObjectWrites((objectKey) =>
    dispatch({ type: 'openObject', objectKey }),
  )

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
      onEvent={dispatch}
      onRetry={read.retry}
      onAdd={() => openCommand('spacewave.create-object')}
    />
  )
}

// useObjectWrites binds the row actions to the Space: its World, its index
// setting and the object open in the Space's viewer.
function useObjectWrites(
  showRelations: (objectKey: string) => void,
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
    const openViewer = (objectKey: string) => navigateToObjects([objectKey])
    const setIndex = async (objectKey: string) => {
      await applySpaceIndexPath(spaceWorld, objectKey)
      toast.success(`${objectKey} opens with the Space`)
    }
    return {
      openViewer,
      showRelations,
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
        if (nextOpen !== (openKey ?? '')) openViewer(nextOpen)
      },
      remove: async (objectKey) => {
        await spaceWorld.deleteObject(objectKey)
      },
      newObject: () => openCommand('spacewave.create-object'),
      canDelete: !!canDeleteObjects,
      indexPath,
    }
  }, [
    spaceWorld,
    navigateToObjects,
    showRelations,
    indexPath,
    openKey,
    openCommand,
    canDeleteObjects,
  ])
}

// movedKey is key after a rename of oldKey to newKey with the keys below it:
// the new key for oldKey itself, the moved key for one below it, and key
// unchanged otherwise.
export function movedKey(key: string, oldKey: string, newKey: string): string {
  if (key === oldKey) return newKey
  if (!key.startsWith(oldKey + '/')) return key
  return newKey + key.slice(oldKey.length)
}
