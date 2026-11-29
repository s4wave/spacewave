import { useCallback, useMemo, useState } from 'react'
import { LuCheck, LuCopy, LuExternalLink } from 'react-icons/lu'

import type { AddTabRequest } from '@s4wave/sdk/layout/layout.pb.js'
import {
  createObjectLayoutAddTabRequest,
  createObjectLayoutObjectInfo,
} from '@s4wave/sdk/layout/world/object-layout.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/SpaceContainerContext.js'
import {
  getObjectTypeIcon,
  getObjectTypeLabel,
} from '@s4wave/web/space/object-tree.js'
import { cn } from '@s4wave/web/style/utils.js'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@s4wave/web/ui/tooltip.js'

import type { ObjectInfo } from './object.pb.js'
import { useTabContext } from './TabContext.js'

export interface ObjectLinkProps {
  objectKey?: string
  objectType?: string
  label?: string
  kind?: string
  status?: string
  componentID?: string
  path?: string
  className?: string
  compact?: boolean
}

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

// useObjectLinkActions binds the open, copy, and open in new tab actions of an
// object link.
function useObjectLinkActions({
  targetKey,
  objectType,
  label,
  componentID,
  path,
}: ObjectLinkTarget & { targetKey: string }) {
  const spaceContainer = SpaceContainerContext.useContextSafe()
  const openObject = useOpenObject()
  const [copied, setCopied] = useState(false)

  const open = useCallback(
    () =>
      openObject({
        objectKey: targetKey,
        objectType,
        label,
        componentID,
        path,
      }),
    [componentID, label, objectType, openObject, path, targetKey],
  )

  const copy = useCallback(() => {
    if (!targetKey) return
    void navigator.clipboard
      .writeText(targetKey)
      .then(() => {
        setCopied(true)
        setTimeout(() => setCopied(false), 2000)
      })
      .catch((err) =>
        console.warn('ObjectLink: failed to copy object key:', err),
      )
  }, [targetKey])

  const openInNewTab = useCallback(() => {
    if (!targetKey) return
    const url = spaceContainer?.buildObjectUrls([targetKey])[0]
    if (url) {
      window.open(url, '_blank', 'noopener,noreferrer')
      return
    }
    spaceContainer?.navigateToObjects([targetKey])
  }, [spaceContainer, targetKey])

  return {
    copied,
    open,
    copy,
    openInNewTab,
    canOpenInNewTab: Boolean(
      targetKey && spaceContainer?.buildObjectUrls([targetKey])[0],
    ),
    hasSpaceContainer: !!spaceContainer,
  }
}

// ObjectLinkPrimary renders the button that opens the object, with its icon,
// label, and kind. The full form sets the kind and status under the label. The
// compact form keeps one line and leads the label with the kind, so a row of
// links still says what each one is.
function ObjectLinkPrimary({
  objectType,
  displayLabel,
  accessibleLabel,
  leadKind,
  detail,
  missing,
  compact,
  onOpen,
}: {
  objectType?: string
  displayLabel: string
  accessibleLabel: string
  leadKind: string
  detail: string
  missing: boolean
  compact: boolean
  onOpen: () => void
}) {
  return (
    <button
      type="button"
      disabled={missing}
      aria-label={'Open ' + accessibleLabel}
      onClick={onOpen}
      className={cn(
        'inline-flex min-w-0 flex-1 items-center gap-2 self-stretch rounded-l-md px-2 text-left transition-colors',
        !compact && 'py-1',
        missing
          ? 'cursor-not-allowed'
          : 'hover:bg-foreground/5 text-foreground',
      )}
    >
      <span aria-hidden className="text-foreground-alt/60 shrink-0">
        {getObjectTypeIcon(objectType ?? '')}
      </span>
      <span className="min-w-0">
        <span className="block truncate font-mono text-xs leading-4">
          {leadKind ? (
            <span className="text-foreground-alt/60 font-sans">
              {leadKind}{' '}
            </span>
          ) : null}
          {missing ? displayLabel || 'Missing ref' : displayLabel}
        </span>
        {detail && !compact ? (
          <span className="text-foreground-alt/50 block truncate text-xs leading-4">
            {detail}
          </span>
        ) : null}
      </span>
    </button>
  )
}

// ObjectLink renders an object reference that opens, copies, or opens the
// object in a new tab.
export function ObjectLink({
  objectKey,
  objectType,
  label,
  kind,
  status,
  componentID,
  path,
  className,
  compact = false,
}: ObjectLinkProps) {
  const targetKey = objectKey?.trim() ?? ''
  const missing = targetKey === ''
  const actions = useObjectLinkActions({
    targetKey,
    objectKey: targetKey,
    objectType,
    label,
    componentID,
    path,
  })
  const { displayLabel, kindLabel, leadKind, accessibleLabel } = useMemo(
    () => objectLinkLabels({ targetKey, label, kind, objectType, compact }),
    [targetKey, label, kind, objectType, compact],
  )
  const buttonSize = compact ? 'h-6 w-6' : 'h-7 w-7'

  return (
    <span
      className={cn(
        'border-foreground/8 bg-foreground/5 text-foreground-alt/80 inline-flex max-w-full items-center rounded-md border align-middle',
        missing && 'border-warning/20 bg-warning/5 text-warning',
        compact ? 'min-h-6' : 'min-h-7',
        className,
      )}
      data-object-link={targetKey || undefined}
      data-missing-object-link={missing ? 'true' : undefined}
    >
      <ObjectLinkPrimary
        objectType={objectType}
        displayLabel={displayLabel}
        accessibleLabel={accessibleLabel}
        leadKind={leadKind}
        detail={[kindLabel, status].filter(Boolean).join(' / ')}
        missing={missing}
        compact={compact}
        onOpen={actions.open}
      />
      {missing ? null : (
        <>
          <Tooltip>
            <TooltipTrigger asChild>
              <button
                type="button"
                aria-label={'Copy ' + accessibleLabel}
                onClick={actions.copy}
                className={cn(
                  'border-foreground/8 hover:bg-foreground/5 inline-flex shrink-0 items-center justify-center border-l transition-colors',
                  buttonSize,
                )}
              >
                {actions.copied ? (
                  <LuCheck aria-hidden className="text-success size-3.5" />
                ) : (
                  <LuCopy aria-hidden className="size-3.5" />
                )}
              </button>
            </TooltipTrigger>
            <TooltipContent side="bottom">
              {actions.copied ? 'Copied' : 'Copy object key'}
            </TooltipContent>
          </Tooltip>
          <Tooltip>
            <TooltipTrigger asChild>
              <button
                type="button"
                aria-label={'Open ' + accessibleLabel + ' in new tab'}
                disabled={
                  !actions.canOpenInNewTab && !actions.hasSpaceContainer
                }
                onClick={actions.openInNewTab}
                className={cn(
                  'border-foreground/8 hover:bg-foreground/5 disabled:text-foreground-alt/30 inline-flex shrink-0 items-center justify-center rounded-r-md border-l transition-colors disabled:cursor-not-allowed disabled:hover:bg-transparent',
                  buttonSize,
                )}
              >
                <LuExternalLink aria-hidden className="size-3.5" />
              </button>
            </TooltipTrigger>
            <TooltipContent side="bottom">Open in new tab</TooltipContent>
          </Tooltip>
        </>
      )}
    </span>
  )
}

// objectLinkLabels derives the texts a link shows and announces. The compact
// label leads with the kind unless the label already says it.
function objectLinkLabels({
  targetKey,
  label,
  kind,
  objectType,
  compact,
}: {
  targetKey: string
  label?: string
  kind?: string
  objectType?: string
  compact: boolean
}) {
  const displayLabel = objectLinkDisplayLabel({ objectKey: targetKey, label })
  const kindLabel = kind || (objectType ? getObjectTypeLabel(objectType) : '')
  const leadKind =
    compact && kindLabel.toLowerCase() !== displayLabel.toLowerCase()
      ? kindLabel
      : ''
  const accessibleLabel =
    (leadKind ? leadKind + ' ' : '') +
    (displayLabel || targetKey || 'missing object ref')
  return { displayLabel, kindLabel, leadKind, accessibleLabel }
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
