import { LuBuilding2 } from 'react-icons/lu'

import { SharedObjectDetails } from '@s4wave/app/sobject/SharedObjectDetails.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/SpaceContainerContext.js'
import { FactRow } from '@s4wave/web/ui/FactList.js'

import { ObjectBrowser } from './browser/ObjectBrowser.js'
import { SpacePlugins } from './SpacePlugins.js'
import { SpaceSettingsEditor } from './SpaceSettingsEditor.js'
import { SpaceDataSection } from './SpaceTransformSection.js'

// SpaceDetailsProps are the Space actions the details panel offers.
export interface SpaceDetailsProps {
  spaceName: string
  canRename: boolean
  canShare: boolean
  orgId?: string
  onClose: () => void
  onSharing: () => void
  onExport: () => void
  onDelete: () => void
  onRename: () => void
  onCreateObject: () => void
  onOrgClick: () => void
}

// SpaceDetails is the Space's bottom bar details panel. It renders inside the
// Space's bottom bar level, so it reads the live Space state from context.
export function SpaceDetails({
  spaceName,
  canRename,
  canShare,
  orgId,
  onClose,
  onSharing,
  onExport,
  onDelete,
  onRename,
  onCreateObject,
  onOrgClick,
}: SpaceDetailsProps) {
  const { orgState, spaceObjectTargets } = SpaceContainerContext.useContext()
  const org = orgId ? orgState?.organization : undefined

  return (
    <SharedObjectDetails
      displayName={spaceName}
      canRename={canRename}
      canShare={canShare}
      onCloseClick={onClose}
      onSharingClick={canShare ? onSharing : undefined}
      onExportClick={onExport}
      onDeleteClick={onDelete}
      onRenameStart={onRename}
      orgIndicator={
        orgId ? (
          <button
            type="button"
            onClick={onOrgClick}
            className="bg-brand/10 text-brand hover:bg-brand/20 flex shrink-0 items-center gap-1 rounded px-1.5 py-0.5 text-xs font-medium transition-colors"
          >
            <LuBuilding2 className="size-2.5" />
            <span className="max-w-20 truncate">
              {org?.displayName || 'Org'}
            </span>
          </button>
        ) : undefined
      }
      orgInfoSection={
        org ? (
          <FactRow
            label="Organization"
            value={`${org.displayName || orgId} (${org.role === 'org:owner' ? 'Owner' : 'Member'})`}
            kind="text"
            control={null}
          />
        ) : undefined
      }
      objectCount={
        spaceObjectTargets
          ? `${spaceObjectTargets.targets.length}${spaceObjectTargets.more ? '+' : ''}`
          : undefined
      }
      onCreateObject={onCreateObject}
      objectsSection={<ObjectBrowser className="h-96 flex-none" />}
      settingsSection={
        <SpaceSettingsEditor
          canEdit={true}
          canRename={canRename}
          displayName={spaceName}
          embedded={true}
          onRenameStart={onRename}
        />
      }
      dataSection={<SpaceDataSection />}
      pluginsSection={<SpacePlugins />}
    />
  )
}
