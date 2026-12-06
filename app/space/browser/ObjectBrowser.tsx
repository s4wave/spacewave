import { useMemo, useReducer } from 'react'

import { useOpenCommand } from '@s4wave/web/command/CommandContext.js'
import { RootContext } from '@s4wave/web/contexts/contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/SpaceContainerContext.js'
import { useObjectTypeMetadata } from '@s4wave/web/hooks/useObjectTypeMetadata.js'

import { SpaceObjectBrowser } from '../SpaceObjectBrowser.js'
import {
  browserReducer,
  initialBrowserState,
  nameTypeWith,
} from './object-browser.js'
import { ObjectBrowserView } from './ObjectBrowserView.js'
import { useBrowserRead } from './useBrowserRead.js'

// ObjectBrowserProps are the props of ObjectBrowser.
export interface ObjectBrowserProps {
  // className sizes the browser in its host. It fills a flex column by
  // default; a host that scrolls gives it a height.
  className?: string
}

/**
 * ObjectBrowser is the Space object browser: the Space's types and their
 * counts, a type's objects, search, an object's relations as a graph or a
 * list, and the key tree as the expert view. It reads through useBrowserRead
 * and draws through ObjectBrowserView, whose presses follow
 * ObjectBrowser.tla.
 */
export function ObjectBrowser({ className }: ObjectBrowserProps) {
  const { spaceState, spaceWorldResource, navigateToObjects } =
    SpaceContainerContext.useContext()
  const rootResource = RootContext.useContext()
  const metadataById = useObjectTypeMetadata(rootResource, spaceState.engineId)
  const nameType = useMemo(() => nameTypeWith(metadataById), [metadataById])
  const openCommand = useOpenCommand()
  const [state, dispatch] = useReducer(browserReducer, initialBrowserState)
  const read = useBrowserRead(spaceWorldResource, state.nav)

  return (
    <ObjectBrowserView
      className={className}
      state={state}
      screen={read.screen}
      data={read.data}
      error={read.error}
      nameType={nameType}
      onEvent={dispatch}
      onRetry={read.retry}
      onOpen={(objectKey) => navigateToObjects([objectKey])}
      onMore={read.more}
      onAdd={() => openCommand('spacewave.create-object')}
      keys={<SpaceObjectBrowser embedded={true} />}
    />
  )
}
