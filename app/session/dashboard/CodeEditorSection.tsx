import { LuKeyboard } from 'react-icons/lu'

import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import {
  SettingsCard,
  SettingsRow,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'

import { useCodeVimMode } from '@s4wave/app/unixfs/useCodeVimMode.js'

/**
 * CodeEditorSection holds the account preferences for the code viewer and
 * editor. Vim keybindings start off so ordinary editing stays the default and
 * the Vim module loads only when enabled.
 */
export function CodeEditorSection() {
  const [vimMode, setVimMode] = useCodeVimMode()

  return (
    <SettingsSection title="Code Editor">
      <SettingsCard>
        <SettingsRow
          title="Vim keybindings"
          description="Use Vim modal navigation and editing in code files."
          action={
            <DashboardButton
              icon={<LuKeyboard aria-hidden className="size-3.5" />}
              aria-label={
                vimMode ? 'Turn off Vim keybindings' : 'Turn on Vim keybindings'
              }
              aria-pressed={vimMode}
              onClick={() => setVimMode(!vimMode)}
              className="w-full justify-center"
            >
              {vimMode ? 'Turn off' : 'Turn on'}
            </DashboardButton>
          }
        />
      </SettingsCard>
    </SettingsSection>
  )
}
