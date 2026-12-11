import { useState } from 'react'
import { LuArrowRight, LuCloud, LuMerge, LuTrash2 } from 'react-icons/lu'

import type { Session } from '@s4wave/sdk/session/session.js'
import { useInvokeCommand } from '@s4wave/web/command/index.js'
import { useSessionNavigate } from '@s4wave/web/contexts/contexts.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import {
  SettingsCard,
  SettingsRow,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'

import { LogoutConfirmDialog } from '../LogoutConfirmDialog.js'
import { DeleteAccountDialog } from './DeleteAccountDialog.js'
import { DeleteSpaceEscapeHatchDialog } from './DeleteSpaceEscapeHatchDialog.js'

export interface SessionActionsSectionProps {
  session: Session | null | undefined
  sessionIdx: number | null
  isLocal: boolean
  showTransfer: boolean
  loggingOut: boolean
  // logoutOpen shows the logout confirmation the header's Logout opens.
  logoutOpen: boolean
  onLogoutOpenChange: (open: boolean) => void
  onLogoutConfirm: () => void
  onUpgradeToCloud: () => void
  // onDeleteAccountRedirect closes the details before a cloud account is
  // deleted through its own flow.
  onDeleteAccountRedirect: () => void
  // onLocalDataDeleted leaves the session after its local data is deleted.
  onLocalDataDeleted: () => void
}

// OpenButton is a row's press that opens another page.
function OpenButton({ onClick }: { onClick: () => void }) {
  return (
    <DashboardButton
      icon={<LuArrowRight aria-hidden className="size-3.5" />}
      onClick={onClick}
      className="w-full justify-center"
    >
      Open
    </DashboardButton>
  )
}

// SessionActionsSection renders the account's tools and deletions as
// settings rows, with their confirmation dialogs.
export function SessionActionsSection({
  session,
  sessionIdx,
  isLocal,
  showTransfer,
  loggingOut,
  logoutOpen,
  onLogoutOpenChange,
  onLogoutConfirm,
  onUpgradeToCloud,
  onDeleteAccountRedirect,
  onLocalDataDeleted,
}: SessionActionsSectionProps) {
  const navigateSession = useSessionNavigate()
  const invokeCommand = useInvokeCommand()
  const [deleteAcctOpen, setDeleteAcctOpen] = useState(false)
  const [deleteSpaceOpen, setDeleteSpaceOpen] = useState(false)

  const deleteLocalData = async () => {
    if (!session || sessionIdx == null) {
      throw new Error('Session is not loaded')
    }
    await session.deleteAccount(sessionIdx)
  }

  const openCloudDeleteFlow = () => {
    setDeleteAcctOpen(false)
    onDeleteAccountRedirect()
    navigateSession({ path: 'delete-account' })
  }

  return (
    <>
      {isLocal && sessionIdx != null && (
        <SettingsSection title="Cloud">
          <SettingsCard>
            <SettingsRow
              title="Upgrade to Cloud"
              description="Sync across devices with Spacewave Cloud."
              action={
                <DashboardButton
                  variant="primary"
                  icon={<LuCloud aria-hidden className="size-3.5" />}
                  onClick={onUpgradeToCloud}
                  className="w-full justify-center"
                >
                  Upgrade
                </DashboardButton>
              }
            />
          </SettingsCard>
        </SettingsSection>
      )}

      <SettingsSection title="Tools">
        <SettingsCard>
          <SettingsRow
            title="Keyboard shortcuts"
            description="Override shortcuts for this account."
            action={
              <OpenButton
                onClick={() =>
                  invokeCommand('spacewave.preferences.keyboard-shortcuts', {
                    scope: 'account',
                  })
                }
              />
            }
          />
          <SettingsRow
            title="Command line"
            description="Connect the spacewave CLI to this session."
            action={
              <OpenButton
                onClick={() => navigateSession({ path: 'settings/cli' })}
              />
            }
          />
          <SettingsRow
            title="Plugins"
            description="Add a plugin from GitHub and check for updates."
            action={
              <OpenButton
                onClick={() => navigateSession({ path: 'settings/plugins' })}
              />
            }
          />
          {showTransfer && (
            <SettingsRow
              title="Transfer sessions"
              description="Merge spaces from another session into this one."
              action={
                <DashboardButton
                  icon={<LuMerge aria-hidden className="size-3.5" />}
                  onClick={() => navigateSession({ path: 'settings/transfer' })}
                  className="w-full justify-center"
                >
                  Transfer
                </DashboardButton>
              }
            />
          )}
        </SettingsCard>
      </SettingsSection>

      <SettingsSection title="Delete">
        <SettingsCard>
          <SettingsRow
            title="Delete a space"
            description="Remove a broken space without opening it."
            action={
              <DashboardButton
                variant="destructive"
                icon={<LuTrash2 aria-hidden className="size-3.5" />}
                onClick={() => setDeleteSpaceOpen(true)}
                disabled={!session}
                className="w-full justify-center"
              >
                Delete…
              </DashboardButton>
            }
          />
          <SettingsRow
            title={isLocal ? 'Delete local data' : 'Delete account'}
            description={
              isLocal
                ? 'Remove this account and all local data.'
                : 'Delete this account and all its data.'
            }
            action={
              <DashboardButton
                variant="destructive"
                icon={<LuTrash2 aria-hidden className="size-3.5" />}
                onClick={() => setDeleteAcctOpen(true)}
                className="w-full justify-center"
              >
                Delete…
              </DashboardButton>
            }
          />
        </SettingsCard>
      </SettingsSection>

      <DeleteAccountDialog
        open={deleteAcctOpen}
        onOpenChange={setDeleteAcctOpen}
        isCloud={!isLocal}
        onConfirm={isLocal ? deleteLocalData : async () => {}}
        onDone={isLocal ? onLocalDataDeleted : openCloudDeleteFlow}
      />
      <DeleteSpaceEscapeHatchDialog
        open={deleteSpaceOpen}
        onOpenChange={setDeleteSpaceOpen}
        session={session ?? null}
      />
      <LogoutConfirmDialog
        open={logoutOpen}
        onOpenChange={onLogoutOpenChange}
        loggingOut={loggingOut}
        onConfirm={onLogoutConfirm}
      />
    </>
  )
}
