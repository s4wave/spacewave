import { ReactDevControls } from '@s4wave/web/devtools/ReactDevControls.js'
import { useReactDev } from '@s4wave/web/devtools/react-dev.js'
import {
  SettingsCard,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'

// DeveloperSection holds this device's developer settings. It is absent where
// none applies, such as a shell without a service worker.
export function DeveloperSection() {
  const control = useReactDev()
  if (!control) return null
  return (
    <SettingsSection title="Developer">
      <SettingsCard>
        <div className="p-3.5">
          <ReactDevControls control={control} />
        </div>
      </SettingsCard>
    </SettingsSection>
  )
}
