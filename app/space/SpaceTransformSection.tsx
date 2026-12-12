import { useStorageBackends } from '@s4wave/app/session/storage/useStorageBackends.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { TransformConfigDisplay } from '@s4wave/web/transform/TransformConfigDisplay.js'
import {
  SettingsBlock,
  SettingsCard,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'

import { SpaceStorageCard } from './SpaceStorageCard.js'

// SpaceDataSection is the Storage and encryption section: where the Space
// stores its data, for accounts with storage backends, and how its blocks are
// encrypted, compressed and checked. It renders nothing until one of the two
// is known.
export function SpaceDataSection() {
  const { spaceState } = SpaceContainerContext.useContext()
  const info = spaceState.transformInfo
  const resource = useStorageBackends()
  const backends = resource.error ? [] : (resource.value?.storageBackends ?? [])
  if (!info && backends.length === 0) return null
  return (
    <SettingsSection title="Storage and encryption">
      <SettingsCard>
        {backends.length !== 0 && <SpaceStorageCard backends={backends} />}
        {info && (
          <SettingsBlock facts>
            <TransformConfigDisplay info={info} />
          </SettingsBlock>
        )}
      </SettingsCard>
    </SettingsSection>
  )
}
