import { useMemo, type ReactNode } from 'react'
import {
  LuBox,
  LuPencil,
  LuSettings,
  LuUserPlus,
  LuUsers,
} from 'react-icons/lu'
import { PiAppStoreLogoBold } from '@s4wave/web/ui/phosphor-icons.js'

import { SpaceSoMeta } from '@s4wave/core/space/space.pb.js'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useContainerDensity } from '@s4wave/web/hooks/useContainerDensity.js'
import { SharedObjectContext } from '@s4wave/web/contexts/resource-contexts.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import {
  InspectorLensTabs,
  type InspectorLens,
} from '@s4wave/web/frame/InspectorLensTabs.js'
import { SettingsSection } from '@s4wave/web/ui/SettingsSection.js'
import { cn } from '@s4wave/web/style/utils.js'
import {
  useStateAtom,
  useStateNamespace,
} from '@s4wave/web/state/persist-store.js'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@s4wave/web/ui/tooltip.js'

import { getBodyTypeName } from './body-type.js'
import { SpaceMembersPanel } from './SpaceMembersPanel.js'

export interface SharedObjectDetailsProps {
  displayName?: string
  canRename?: boolean
  canShare?: boolean
  onCloseClick?: () => void
  onSharingClick?: () => void
  onRenameStart?: () => void
  orgIndicator?: ReactNode
  // objectsSection is the Objects lens: a browser that names, counts and
  // adds objects in its own bar.
  objectsSection?: ReactNode
  // settingsSection is the Settings lens: the caller's column of titled
  // settings sections. Without it the Inspector has no Settings lens.
  settingsSection?: ReactNode
}

// SharedObjectLens is one of the Inspector's views of the shared object:
// its objects, its members, or its settings.
type SharedObjectLens = 'objects' | 'members' | 'settings'

// defaultLensFor picks the lens shown before the person chooses one.
function defaultLensFor(hasObjects: boolean): SharedObjectLens {
  return hasObjects ? 'objects' : 'members'
}

/** resolveObjectName returns the display name, falling back to the Space meta. */
function resolveObjectName(
  displayName: string | undefined,
  bodyMeta: Uint8Array | undefined,
): string {
  if (displayName) return displayName
  if (!bodyMeta || bodyMeta.length === 0) return 'Untitled'
  return SpaceSoMeta.fromBinary(bodyMeta).name || 'Untitled'
}

/** SharedObjectTitle renders the object title, which a double-click renames. */
function SharedObjectTitle({
  objectName,
  onRenameStart,
}: {
  objectName: string
  onRenameStart?: () => void
}) {
  return (
    <span
      className={cn(
        onRenameStart &&
          'hover:text-foreground-alt cursor-text transition-colors',
      )}
      onDoubleClick={
        onRenameStart
          ? (e) => {
              e.preventDefault()
              e.stopPropagation()
              onRenameStart()
            }
          : undefined
      }
    >
      {objectName}
    </span>
  )
}

/** RenameAction renders the header's Rename button. */
function RenameAction({ onRenameStart }: { onRenameStart: () => void }) {
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <DashboardButton
          icon={<LuPencil aria-hidden className="size-3.5" />}
          onClick={onRenameStart}
          aria-label="Rename"
        >
          <span className="hidden md:inline">Rename</span>
        </DashboardButton>
      </TooltipTrigger>
      <TooltipContent side="bottom">Rename space</TooltipContent>
    </Tooltip>
  )
}

// SharedObjectDetails is the Space Inspector: lens tabs for the Space's
// objects, its members, and its settings, each drawn as titled settings
// sections. A lens reads only once selected.
export function SharedObjectDetails({
  displayName,
  canRename,
  canShare = true,
  onCloseClick,
  onSharingClick,
  onRenameStart,
  orgIndicator,
  objectsSection,
  settingsSection,
}: SharedObjectDetailsProps) {
  const { ref: containerRef, density } = useContainerDensity()
  const compact = density === 'compact'
  const sharedObject = useResourceValue(SharedObjectContext.useContext())
  const meta = sharedObject?.meta
  const ns = useStateNamespace(['details'])
  const [storedLens, setLens] = useStateAtom<SharedObjectLens>(
    ns,
    'lens',
    defaultLensFor(!!objectsSection),
  )
  // A stored lens falls back when this object does not have it.
  const lens =
    (storedLens === 'objects' && !objectsSection) ||
    (storedLens === 'settings' && !settingsSection)
      ? 'members'
      : storedLens

  const bodyMeta = meta?.sharedObjectMeta?.bodyMeta
  const objectName = useMemo(
    () => resolveObjectName(displayName, bodyMeta),
    [displayName, bodyMeta],
  )

  const rename = canRename ? onRenameStart : undefined
  const invite = canShare ? onSharingClick : undefined

  const lenses: InspectorLens<SharedObjectLens>[] = []
  if (objectsSection) {
    lenses.push({
      id: 'objects',
      label: 'Objects',
      icon: <LuBox aria-hidden className="size-3.5" />,
      content: objectsSection,
      fill: true,
    })
  }
  lenses.push({
    id: 'members',
    label: 'Members',
    icon: <LuUsers aria-hidden className="size-3.5" />,
    content: (
      <SettingsSection
        title="Members"
        action={
          invite && (
            <DashboardButton
              variant="default"
              icon={<LuUserPlus aria-hidden className="size-3.5" />}
              onClick={invite}
            >
              Invite
            </DashboardButton>
          )
        }
      >
        <SpaceMembersPanel compact={compact} />
      </SettingsSection>
    ),
  })
  if (settingsSection) {
    lenses.push({
      id: 'settings',
      label: 'Settings',
      icon: <LuSettings aria-hidden className="size-3.5" />,
      content: settingsSection,
    })
  }

  return (
    <InspectorLensTabs
      shell={{
        containerRef,
        compact,
        icon: <PiAppStoreLogoBold />,
        title: (
          <SharedObjectTitle objectName={objectName} onRenameStart={rename} />
        ),
        scope: getBodyTypeName(meta?.sharedObjectMeta?.bodyType ?? 'unknown'),
        titleAddon: orgIndicator,
        actions: rename ? <RenameAction onRenameStart={rename} /> : undefined,
        onClose: onCloseClick,
      }}
      lenses={lenses}
      lens={lens}
      onLensChange={setLens}
    />
  )
}
