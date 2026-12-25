import { useCallback, useId } from 'react'
import { LuPencil } from 'react-icons/lu'

import type { Session } from '@s4wave/sdk/session/session.js'
import { SettingsSection } from '@s4wave/web/ui/SettingsSection.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { InfoCard } from '@s4wave/web/ui/InfoCard.js'

import { DisplayNameForm } from '../DisplayNameEditor.js'
import { useDisplayNameEditor } from '../display-name-editor.js'

export interface DisplayNameCardProps {
  session: Session | null | undefined
  currentDisplayName: string
}

// DisplayNameCard renders the local account section with an editable display
// name.
export function DisplayNameCard({
  session,
  currentDisplayName,
}: DisplayNameCardProps) {
  const inputId = useId()
  const setName = useCallback(
    async (displayName: string) => {
      if (!session) throw new Error('The account is not open')
      await session.setDisplayName(displayName)
    },
    [session],
  )
  const editor = useDisplayNameEditor(currentDisplayName, setName)

  return (
    <SettingsSection title="Profile">
      <InfoCard>
        <div className="space-y-2">
          <div>
            <label
              htmlFor={inputId}
              className="text-foreground-alt mb-1 block text-xs select-none"
            >
              Display Name
            </label>
            {editor.state.kind !== 'viewing' ? (
              <DisplayNameForm
                inputId={inputId}
                editor={editor}
                label="Display Name"
              />
            ) : (
              <div className="flex items-center justify-between gap-2">
                <button
                  type="button"
                  className="text-foreground hover:text-foreground-alt min-w-0 flex-1 cursor-text text-left text-xs transition-colors [@media(pointer:coarse)]:min-h-11"
                  onClick={editor.start}
                >
                  {currentDisplayName || 'Unnamed account'}
                </button>
                <DashboardButton
                  icon={<LuPencil aria-hidden className="size-3" />}
                  onClick={editor.start}
                >
                  Edit
                </DashboardButton>
              </div>
            )}
            <p className="text-foreground-alt mt-1.5 text-xs">
              Shown on your devices. People you share a Space with don&apos;t
              see it.
            </p>
          </div>
        </div>
      </InfoCard>
    </SettingsSection>
  )
}
