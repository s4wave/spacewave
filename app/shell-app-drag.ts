import type { DragEvent as ReactDragEvent } from 'react'
import type { IJsonTabNode, Node } from '@aptre/flex-layout'
import {
  appDragOpenableRoutePath,
  readAppDragEnvelopeWithActiveFallback,
} from '@s4wave/web/dnd/app-drag.js'
import {
  generateTabId,
  getTabNameFromPath,
  type ShellTab,
} from './shell-tab.js'

export interface ShellExternalDragResult {
  json: IJsonTabNode
  onDrop: (node?: Node) => void
}

export function buildShellExternalDrag(
  event: ReactDragEvent<HTMLElement>,
  onAddTabs: (tabs: ShellTab[], node?: Node) => void,
): ShellExternalDragResult | undefined {
  const envelope = readAppDragEnvelopeWithActiveFallback(event.dataTransfer)
  const tabs =
    envelope?.items.flatMap((item) => {
      // Open the first capability that names an app route, whether it
      // describes an object or only a route.
      const routePath = item.capabilities
        .map((cap) =>
          cap.kind === 'openable' ? appDragOpenableRoutePath(cap.value) : '',
        )
        .find((path) => !!path)
      if (!routePath) return []

      return [
        {
          id: generateTabId(),
          name: item.label || getTabNameFromPath(routePath),
          path: routePath,
        },
      ]
    }) ?? []
  const firstTab = tabs[0]
  if (!firstTab) return undefined

  return {
    json: {
      type: 'tab',
      id: firstTab.id,
      name: firstTab.name,
      component: 'shell-content',
    },
    onDrop: (node) => {
      onAddTabs(
        node ? [{ ...firstTab, id: node.getId() }, ...tabs.slice(1)] : tabs,
        node,
      )
    },
  }
}
