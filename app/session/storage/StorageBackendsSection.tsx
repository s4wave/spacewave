import { useState } from 'react'
import { LuPlus } from 'react-icons/lu'

import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import {
  SettingsCard,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'

import { AddStorageDialog } from './AddStorageDialog.js'
import { StorageBackendRow } from './StorageBackendRow.js'
import { useStorageBackends } from './useStorageBackends.js'

// StorageBackendsSection lists the buckets the account stores Spaces in and
// adds new ones. Sessions that cannot hold storage backends see nothing.
export function StorageBackendsSection() {
  const resource = useStorageBackends()
  const [adding, setAdding] = useState(false)

  const value = resource.value
  if (resource.error || !value) {
    return null
  }
  const backends = value.storageBackends ?? []
  const defaultId = value.defaultStorageBackendId ?? ''
  const defaultName =
    backends.find((b) => b.backend?.id === defaultId)?.backend?.displayName ??
    ''

  return (
    <div data-testid="storage-backends">
      <SettingsSection
        title="Where new Spaces are stored"
        description={
          defaultName
            ? `New Spaces go to ${defaultName}. Existing Spaces stay where they are.`
            : "New Spaces go to the account's own storage."
        }
        action={
          <DashboardButton
            icon={<LuPlus className="size-3.5" />}
            onClick={() => setAdding(true)}
            className="shrink-0"
          >
            Add storage
          </DashboardButton>
        }
      >
        <SettingsCard>
          {backends.length === 0 ? (
            <p className="text-foreground-alt/60 px-3.5 py-3 text-xs leading-relaxed">
              Add an S3-compatible bucket, such as Amazon S3, Cloudflare R2, or
              Backblaze B2, to keep new Spaces in storage you own. Existing
              Spaces stay where they are.
            </p>
          ) : (
            backends.map((info) => (
              <StorageBackendRow
                key={info.backend?.id}
                info={info}
                isDefault={info.backend?.id === defaultId}
              />
            ))
          )}
        </SettingsCard>
      </SettingsSection>

      <AddStorageDialog
        open={adding}
        onOpenChange={setAdding}
        firstBackend={backends.length === 0}
      />
    </div>
  )
}
