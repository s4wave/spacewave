import { useCallback } from 'react'
import { LuCpu, LuHardDrive } from 'react-icons/lu'

import { useNavigate } from '@s4wave/web/router/router-context.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { useSessionInfo } from '@s4wave/web/hooks/useSessionInfo.js'

import { SettingsCard } from '@s4wave/web/ui/SettingsSection.js'

import { SettingsPage } from './SettingsPage.js'

// MigrationPage renders a placeholder settings page for provider migration.
// The page shows the current provider type and a coming-soon message.
export function MigrationPage() {
  const sessionResource = SessionContext.useContext()
  const session = useResourceValue(sessionResource)
  const navigate = useNavigate()

  const { providerId } = useSessionInfo(session)
  const isLocal = providerId === 'local'

  const handleBack = useCallback(() => {
    navigate({ path: '../../' })
  }, [navigate])

  return (
    <SettingsPage
      icon={<LuHardDrive />}
      title="Provider migration"
      onBack={handleBack}
    >
      <SettingsCard>
        <div className="flex items-center gap-3 px-3.5 py-3">
          <div className="bg-foreground/5 flex size-7 shrink-0 items-center justify-center rounded-md">
            <LuCpu className="text-foreground-alt size-4" />
          </div>
          <div className="min-w-0">
            <p className="text-foreground text-xs font-medium">
              Current provider
            </p>
            <p className="text-foreground-alt text-xs">
              {isLocal ? 'Local (browser storage)' : 'Spacewave Cloud'}
            </p>
          </div>
        </div>
        <p className="text-foreground-alt px-3.5 py-3 text-xs">
          Switching between Local and Spacewave Cloud is coming soon.
        </p>
      </SettingsCard>
    </SettingsPage>
  )
}
