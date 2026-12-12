import { useCallback } from 'react'
import { LuDatabase, LuShieldCheck } from 'react-icons/lu'

import { SettingsPage } from '@s4wave/app/session/settings/SettingsPage.js'
import { useSessionNavigate } from '@s4wave/web/contexts/resource-contexts.js'

import { StorageBackendsSection } from './StorageBackendsSection.js'
import { StorageHealth } from './StorageHealth.js'

interface StorageHealthPageProps {
  recovery?: boolean
  storageIncident?: boolean
}

// StorageHealthPage renders the session storage settings and dedicated recovery route.
export function StorageHealthPage({
  recovery = false,
  storageIncident = false,
}: StorageHealthPageProps) {
  const navigateSession = useSessionNavigate()
  const handleBack = useCallback(() => {
    navigateSession({ path: '' })
  }, [navigateSession])
  const handleOpenRecovery = useCallback(() => {
    navigateSession({ path: 'settings/storage/recovery' })
  }, [navigateSession])
  const handleLinkDevice = useCallback(() => {
    navigateSession({ path: 'setup/link-device' })
  }, [navigateSession])
  const handleUseCloud = useCallback(() => {
    navigateSession({ path: 'plan' })
  }, [navigateSession])

  const Icon = recovery ? LuShieldCheck : LuDatabase
  return (
    <SettingsPage
      icon={<Icon />}
      title={recovery ? 'Storage recovery' : 'Storage'}
      onBack={handleBack}
    >
      <StorageHealth
        mode={recovery ? 'recovery' : 'settings'}
        storageIncident={storageIncident}
        onOpenRecovery={recovery ? undefined : handleOpenRecovery}
        onLinkDevice={handleLinkDevice}
        onUseCloud={handleUseCloud}
      />
      {!recovery && <StorageBackendsSection />}
    </SettingsPage>
  )
}
