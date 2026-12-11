import { useCallback } from 'react'

import { StorageBackendsSection } from './StorageBackendsSection.js'
import { StorageHealth } from './StorageHealth.js'

interface StorageHealthSectionProps {
  onNavigateToPath: (path: string) => void
}

// StorageHealthSection places the shared storage-health surface, which draws
// its own titled sections, on the Account Inspector's Storage lens.
export function StorageHealthSection({
  onNavigateToPath,
}: StorageHealthSectionProps) {
  const handleOpenRecovery = useCallback(() => {
    onNavigateToPath('settings/storage/recovery')
  }, [onNavigateToPath])
  const handleLinkDevice = useCallback(() => {
    onNavigateToPath('setup/link-device')
  }, [onNavigateToPath])
  const handleUseCloud = useCallback(() => {
    onNavigateToPath('plan')
  }, [onNavigateToPath])

  return (
    <div className="space-y-6">
      <StorageHealth
        mode="settings"
        onOpenRecovery={handleOpenRecovery}
        onLinkDevice={handleLinkDevice}
        onUseCloud={handleUseCloud}
      />
      <StorageBackendsSection />
    </div>
  )
}
