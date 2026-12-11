import { useMemo, type ReactNode } from 'react'
import {
  LuBox,
  LuDownload,
  LuPencil,
  LuPlus,
  LuSettings,
  LuTrash2,
  LuUserPlus,
  LuUsers,
} from 'react-icons/lu'
import { PiAppStoreLogoBold } from '@s4wave/web/ui/phosphor-icons.js'

import { SpaceSoMeta } from '@s4wave/core/space/space.pb.js'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useContainerDensity } from '@s4wave/web/hooks/useContainerDensity.js'
import { SharedObjectContext } from '@s4wave/web/contexts/contexts.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import {
  InspectorLensTabs,
  type InspectorLens,
} from '@s4wave/web/frame/InspectorLensTabs.js'
import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'
import {
  SettingsCard,
  SettingsRow,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'
import { cn } from '@s4wave/web/style/utils.js'
import { useStateAtom, useStateNamespace } from '@s4wave/web/state/persist.js'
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
  onExportClick?: () => void
  onDeleteClick?: () => void
  onRenameStart?: () => void
  // onCreateObject offers New object on the Objects lens.
  onCreateObject?: () => void
  orgIndicator?: ReactNode
  orgInfoSection?: ReactNode
  // objectCount is the number of objects, such as "12" or "200+".
  objectCount?: string
  objectsSection?: ReactNode
  settingsSection?: ReactNode
  dataSection?: ReactNode
  pluginsSection?: ReactNode
}

// SharedObjectLens is one of the Inspector's views of the shared object:
// its objects, its members, or its settings and data.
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

// IdFact shows an identifier with a copy press, or Unknown as plain text
// while the object's metadata has not arrived.
function IdFact({ label, value }: { label: string; value?: string }) {
  if (!value) {
    return <FactRow label={label} value="Unknown" kind="text" control={null} />
  }
  return <FactRow label={label} value={value} />
}

/** SharedObjectSettings is the Settings lens: the caller's settings, its
 * plugins, the Data card that exports or deletes the object, and the
 * object's identifiers. */
function SharedObjectSettings({
  settingsSection,
  pluginsSection,
  dataSection,
  onExportClick,
  onDeleteClick,
  sharedObjectId,
  blockStoreId,
  peerId,
  orgInfoSection,
}: {
  settingsSection?: ReactNode
  pluginsSection?: ReactNode
  dataSection?: ReactNode
  onExportClick?: () => void
  onDeleteClick?: () => void
  sharedObjectId?: string
  blockStoreId?: string
  peerId?: string
  orgInfoSection?: ReactNode
}) {
  return (
    <div className="space-y-6">
      {settingsSection && (
        <SettingsSection title="General">
          <div className="space-y-2">{settingsSection}</div>
        </SettingsSection>
      )}

      {pluginsSection && (
        <SettingsSection title="Plugins">
          <SettingsCard>
            <div className="p-3.5">{pluginsSection}</div>
          </SettingsCard>
        </SettingsSection>
      )}

      <SettingsSection title="Data">
        <div className="space-y-2">
          {(onExportClick || onDeleteClick) && (
            <SettingsCard>
              {onExportClick && (
                <SettingsRow
                  title="Export space"
                  description="Download this space's contents."
                  action={
                    <DashboardButton
                      variant="default"
                      icon={<LuDownload aria-hidden className="size-3.5" />}
                      onClick={onExportClick}
                      className="w-full justify-center"
                    >
                      Export
                    </DashboardButton>
                  }
                />
              )}
              {onDeleteClick && (
                <SettingsRow
                  title="Delete space"
                  description="This cannot be undone."
                  action={
                    <DashboardButton
                      variant="destructive"
                      icon={<LuTrash2 aria-hidden className="size-3.5" />}
                      onClick={onDeleteClick}
                      className="w-full justify-center"
                    >
                      Delete…
                    </DashboardButton>
                  }
                />
              )}
            </SettingsCard>
          )}
          {dataSection}
        </div>
      </SettingsSection>

      <SettingsSection title="Details">
        <SettingsCard>
          <div className="px-3.5 py-1.5">
            <FactList>
              <IdFact label="Object ID" value={sharedObjectId} />
              <IdFact label="Block store" value={blockStoreId} />
              <IdFact label="Peer ID" value={peerId} />
              {orgInfoSection}
            </FactList>
          </div>
        </SettingsCard>
      </SettingsSection>
    </div>
  )
}

// SharedObjectDetails is the Space Inspector: lens tabs for the Space's
// objects, its members, and its settings and data, each drawn as titled
// settings sections. A lens reads only once selected.
export function SharedObjectDetails({
  displayName,
  canRename,
  canShare = true,
  onCloseClick,
  onSharingClick,
  onExportClick,
  onDeleteClick,
  onRenameStart,
  onCreateObject,
  orgIndicator,
  orgInfoSection,
  objectCount,
  objectsSection,
  settingsSection,
  dataSection,
  pluginsSection,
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
  // A stored Objects lens falls back when this object has no objects list.
  const lens =
    storedLens === 'objects' && !objectsSection ? 'members' : storedLens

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
      content: (
        <SettingsSection
          title="Objects"
          description={
            objectCount
              ? `${objectCount} ${objectCount === '1' ? 'object' : 'objects'}`
              : undefined
          }
          action={
            onCreateObject && (
              <DashboardButton
                variant="primary"
                icon={<LuPlus aria-hidden className="size-3.5" />}
                onClick={onCreateObject}
              >
                New object
              </DashboardButton>
            )
          }
        >
          {objectsSection}
        </SettingsSection>
      ),
    })
  }
  lenses.push(
    {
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
    },
    {
      id: 'settings',
      label: 'Settings',
      icon: <LuSettings aria-hidden className="size-3.5" />,
      content: (
        <SharedObjectSettings
          settingsSection={settingsSection}
          pluginsSection={pluginsSection}
          dataSection={dataSection}
          onExportClick={onExportClick}
          onDeleteClick={onDeleteClick}
          sharedObjectId={meta?.sharedObjectId}
          blockStoreId={meta?.blockStoreId}
          peerId={meta?.peerId}
          orgInfoSection={orgInfoSection}
        />
      ),
    },
  )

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
