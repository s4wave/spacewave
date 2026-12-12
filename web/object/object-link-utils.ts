import { useCallback } from 'react'

import type { AddTabRequest } from '@s4wave/sdk/layout/layout.pb.js'
import {
  createObjectLayoutAddTabRequest,
  createObjectLayoutObjectInfo,
} from '@s4wave/sdk/layout/world/object-layout.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'

import type { ObjectInfo } from './object.pb.js'
import { useTabContext } from './tab-context.js'

export interface ObjectLinkTarget {
  objectKey: string
  objectType?: string
  label?: string
  componentID?: string
  path?: string
}

// useOpenObject returns the function that opens an object's viewer: as a
// tab beside the current one inside an object layout, and otherwise by
// navigating the space container.
export function useOpenObject(): (target: ObjectLinkTarget) => void {
  const spaceContainer = SpaceContainerContext.useContextSafe()
  const tabContext = useTabContext()
  return useCallback(
    (target: ObjectLinkTarget) => {
      if (!target.objectKey) return
      if (tabContext?.isObjectLayout) {
        void tabContext
          .addTab(
            createObjectLinkAddTabRequest({
              ...target,
              currentTabId: tabContext.tabId,
            }),
          )
          .catch((err) => console.warn('ObjectLink: failed to add tab:', err))
        return
      }
      spaceContainer?.navigateToObjects([target.objectKey])
    },
    [spaceContainer, tabContext],
  )
}

export function createObjectLinkAddTabRequest(
  target: ObjectLinkTarget & { currentTabId?: string },
): AddTabRequest {
  return createObjectLayoutAddTabRequest({
    afterTabId: target.currentTabId,
    select: true,
    id: objectLinkTabId(target),
    name: objectLinkDisplayLabel(target),
    objectKey: target.objectKey,
    objectType: target.objectType,
    componentID: target.componentID,
    path: target.path,
    helpText: target.objectKey,
    enableClose: true,
  })
}

export function createObjectLinkObjectInfo(
  target: ObjectLinkTarget,
): ObjectInfo {
  return createObjectLayoutObjectInfo(target)
}

export function objectLinkTabId(target: ObjectLinkTarget): string {
  const raw = [
    target.objectKey,
    target.objectType,
    target.componentID,
    target.path,
  ]
    .filter(Boolean)
    .join('|')
  const slug =
    raw
      .toLowerCase()
      .replace(/[^a-z0-9]+/gu, '-')
      .replace(/^-+|-+$/gu, '')
      .slice(0, 80) || 'object'
  return 'object-link-' + slug + '-' + stableHash(raw)
}

export function objectLinkDisplayLabel(target: {
  objectKey?: string
  label?: string
}): string {
  const label = target.label?.trim()
  if (label) return label
  const key = target.objectKey?.trim()
  if (!key) return 'Missing ref'
  const parts = key.split('/').filter(Boolean)
  return parts.at(-1) ?? key
}

function stableHash(value: string): string {
  const hash = Array.from(value).reduce(
    (acc, char) => Math.imul(acc ^ char.charCodeAt(0), 16777619),
    2166136261,
  )
  return (hash >>> 0).toString(36)
}
