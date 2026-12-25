import { useEffect, useRef } from 'react'
import { LuDownload, LuTrash2 } from 'react-icons/lu'

import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useSettingsAnchor } from '@s4wave/app/sobject/details-lens.js'
import { SharedObjectContext } from '@s4wave/web/contexts/resource-contexts.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { FactList, FactRow } from '@s4wave/web/ui/FactList.js'
import {
  SettingsBlock,
  SettingsCard,
  SettingsRow,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'

import { SpaceBackfillSection } from './SpaceBackfillSection.js'
import { SpaceControlSection } from './SpaceControlSection.js'
import { SpacePlugins } from './SpacePlugins.js'
import { SpaceRecoverySection } from './SpaceRecoverySection.js'
import { SpaceSettingsEditor } from './SpaceSettingsEditor.js'
import { SpaceSyncSection } from './SpaceSyncSection.js'
import { SpaceDataSection } from './SpaceTransformSection.js'
import { TechnicalDetailsRow } from './technical-details.js'

// SpaceSettingsProps are the Space actions the Settings lens offers.
export interface SpaceSettingsProps {
  // orgId is the organization that owns the Space, empty for a personal one.
  orgId?: string
  onExport?: () => void
  onDelete?: () => void
}

// SpaceSettings is the Settings lens of the Space Inspector: one column of
// titled sections, each a card of rows. The order runs from what a member
// changes most to what they change least: the Space's general settings, how
// it syncs and who controls it, where it is stored, its plugins, its
// identifiers, and last the actions that export or delete it. A section whose
// state has not arrived renders nothing.
export function SpaceSettings({
  orgId,
  onExport,
  onDelete,
}: SpaceSettingsProps) {
  return (
    <div className="space-y-6">
      <SpaceSettingsEditor canEdit={true} />
      <SpaceSyncSection />
      <SpaceControlSection />
      <SpaceRecoverySection />
      <SpaceBackfillSection />
      <SpaceDataSection />
      <PluginsSection />
      <SpaceDetailsSection orgId={orgId} />
      {(onExport || onDelete) && (
        <SettingsSection title="Export and delete">
          <SettingsCard>
            {onExport && (
              <SettingsRow
                title="Export Space"
                description="Download a copy of everything in it."
                action={
                  <DashboardButton
                    variant="default"
                    icon={<LuDownload aria-hidden className="size-3.5" />}
                    onClick={onExport}
                    className="w-full justify-center"
                  >
                    Export
                  </DashboardButton>
                }
              />
            )}
            {onDelete && (
              <SettingsRow
                title="Delete Space"
                description="This can't be undone."
                action={
                  <DashboardButton
                    variant="destructive"
                    icon={<LuTrash2 aria-hidden className="size-3.5" />}
                    onClick={onDelete}
                    className="w-full justify-center"
                  >
                    Delete…
                  </DashboardButton>
                }
              />
            )}
          </SettingsCard>
        </SettingsSection>
      )}
    </div>
  )
}

// scrollToTopOf scrolls the settings list to an element. scrollIntoView would
// also scroll the clipped frames around the list, which have no scrollbar to
// undo it and push the Inspector's header out of view.
function scrollToTopOf(element: HTMLElement) {
  let list = element.parentElement
  while (list && !/auto|scroll/.test(getComputedStyle(list).overflowY)) {
    list = list.parentElement
  }
  if (!list) return
  list.scrollTop +=
    element.getBoundingClientRect().top - list.getBoundingClientRect().top
}

// PluginsSection is the Plugins section, which scrolls itself into view when
// the Inspector was opened at it.
function PluginsSection() {
  const [anchor, setAnchor] = useSettingsAnchor()
  const ref = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (anchor !== 'plugins') return
    if (ref.current) scrollToTopOf(ref.current)
    setAnchor('')
  }, [anchor, setAnchor])
  return (
    <div ref={ref}>
      <SpacePlugins />
    </div>
  )
}

// IdFact shows an identifier with a copy press, or Not loaded yet as plain
// text while the object's metadata has not arrived.
function IdFact({ label, value }: { label: string; value?: string }) {
  if (!value) {
    return (
      <FactRow
        label={label}
        value="Not loaded yet"
        kind="text"
        control={null}
      />
    )
  }
  return <FactRow label={label} value={value} />
}

// SpaceDetailsSection is the Details section: the Space's identifiers and
// owning organization, and the technical details choice the other sections
// read.
function SpaceDetailsSection({ orgId }: { orgId?: string }) {
  const { orgState } = SpaceContainerContext.useContext()
  const meta = useResourceValue(SharedObjectContext.useContext())?.meta
  const org = orgId ? orgState?.organization : undefined
  return (
    <SettingsSection title="Details">
      <SettingsCard>
        <SettingsBlock facts>
          <FactList>
            <IdFact label="Space ID" value={meta?.sharedObjectId} />
            <IdFact label="Storage ID" value={meta?.blockStoreId} />
            <IdFact label="Peer ID" value={meta?.peerId} />
            {org && (
              <FactRow
                label="Organization"
                value={`${org.displayName || orgId} (${org.role === 'org:owner' ? 'Owner' : 'Member'})`}
                kind="text"
                control={null}
              />
            )}
          </FactList>
        </SettingsBlock>
        <TechnicalDetailsRow />
      </SettingsCard>
    </SettingsSection>
  )
}
