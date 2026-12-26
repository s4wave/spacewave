import { useCallback, useReducer, useState } from 'react'
import { LuLink, LuLogOut, LuRefreshCw, LuUnlink } from 'react-icons/lu'

import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import {
  useResourceValue,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import type { Account } from '@s4wave/sdk/account/account.js'
import {
  AccountEscalationIntentKind,
  AccountSessionKind,
  type AccountSession,
} from '@s4wave/sdk/account/account.pb.js'
import { useSessionNavigate } from '@s4wave/web/contexts/resource-contexts.js'
import { CardButton } from '@s4wave/web/ui/CardButton.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import {
  SettingsBlock,
  SettingsCard,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'
import { toast } from '@s4wave/web/ui/toast.js'

import { AuthConfirmDialog, type AuthCredential } from './AuthConfirmDialog.js'
import { RowQuestion } from './RowQuestion.js'
import { buildEntityCredential } from './auth-credential.js'

export interface SessionsSectionProps {
  account: Resource<Account>
  isLocal: boolean
  retainStepUp?: boolean
  onLinkDeviceClick?: () => void
}

// DeviceSteps says, by peer ID, which devices ask before they go and which the
// account is removing.
type DeviceSteps = ReadonlyMap<string, 'asking' | 'removing'>

interface DeviceAction {
  type: 'ask' | 'remove' | 'clear'
  peerId: string
}

// reduceDeviceSteps changes one device's step. Asking about a device closes
// the question of another, but leaves the devices being removed as they are.
function reduceDeviceSteps(
  steps: DeviceSteps,
  { type, peerId }: DeviceAction,
): DeviceSteps {
  switch (type) {
    case 'ask':
      return new Map([
        ...[...steps].filter(([, step]) => step === 'removing'),
        [peerId, 'asking'],
      ])
    case 'remove':
      return new Map([...steps, [peerId, 'removing']])
    case 'clear':
      return new Map([...steps].filter(([id]) => id !== peerId))
  }
}

// useSessionActions unlinks local sessions and signs out cloud sessions. A
// cloud session opens a revoke step-up for the row, which handleConfirmRevoke
// completes.
function useSessionActions(account: Resource<Account>) {
  const mountedAccount = useResourceValue(account)
  const [steps, dispatch] = useReducer(
    reduceDeviceSteps,
    new Map() as DeviceSteps,
  )
  const [revokeRow, setRevokeRow] = useState<AccountSession | null>(null)

  // A linked device unlinks from its row, which asks first. A cloud session
  // needs a step-up.
  const handleRowAction = (row: AccountSession) => {
    if (!row.peerId || row.currentSession) return
    if (isLocalSession(row)) dispatch({ type: 'ask', peerId: row.peerId })
    else setRevokeRow(row)
  }

  const handleUnlink = async (row: AccountSession) => {
    const peerId = row.peerId ?? ''
    if (!mountedAccount || !peerId) return
    dispatch({ type: 'remove', peerId })
    try {
      await mountedAccount.revokeSession({ sessionPeerId: peerId })
    } catch (err) {
      toast.error(`Could not unlink ${row.label || peerId}`, {
        description: err instanceof Error ? err.message : undefined,
      })
    } finally {
      dispatch({ type: 'clear', peerId })
    }
  }

  // The step-up of one device can end after another's opened, so each closes
  // only its own.
  const closeRevoke = (peerId: string | undefined) =>
    setRevokeRow((cur) => (cur?.peerId === peerId ? null : cur))

  const handleConfirmRevoke = async (credential: AuthCredential) => {
    const peerId = revokeRow?.peerId ?? ''
    if (!mountedAccount || !peerId) return

    dispatch({ type: 'remove', peerId })
    try {
      await mountedAccount.revokeSession({
        sessionPeerId: peerId,
        credential: buildEntityCredential(credential),
      })
      closeRevoke(peerId)
    } finally {
      dispatch({ type: 'clear', peerId })
    }
  }

  return {
    steps,
    revokeRow,
    closeRevoke,
    cancelUnlink: (row: AccountSession) =>
      dispatch({ type: 'clear', peerId: row.peerId ?? '' }),
    handleRowAction,
    handleUnlink,
    handleConfirmRevoke,
  }
}

// SessionsSection renders the provider-account attached session list for both
// local and cloud providers.
export function SessionsSection({
  account,
  isLocal,
  retainStepUp = false,
  onLinkDeviceClick,
}: SessionsSectionProps) {
  const navigateSession = useSessionNavigate()
  const sessionsResource = useStreamingResource(
    account,
    useCallback(
      (value: NonNullable<Account>, signal: AbortSignal) =>
        value.watchSessions({}, signal),
      [],
    ),
    [],
  )
  const rows: AccountSession[] = sessionsResource.value?.sessions ?? []
  const actions = useSessionActions(account)

  const handleLinkDeviceClick = () => {
    if (onLinkDeviceClick) {
      onLinkDeviceClick()
      return
    }
    navigateSession({ path: 'setup/link-device' })
  }

  // The device in use leads the list, so the rest read as the others.
  const ordered = [
    ...rows.filter((row) => row.currentSession),
    ...rows.filter((row) => !row.currentSession),
  ]

  return (
    <SettingsSection
      title="Devices"
      action={
        <DashboardButton
          icon={<LuLink aria-hidden className="size-3.5" />}
          onClick={handleLinkDeviceClick}
        >
          Link a device
        </DashboardButton>
      }
    >
      <SettingsCard>
        {sessionsResource.error ? (
          <SettingsBlock>
            <div role="alert" className="flex items-center gap-3">
              <p className="text-destructive min-w-0 flex-1 text-xs break-words">
                Could not load your devices: {sessionsResource.error.message}
              </p>
              <DashboardButton
                icon={<LuRefreshCw aria-hidden className="size-3.5" />}
                onClick={sessionsResource.retry}
              >
                Retry
              </DashboardButton>
            </div>
          </SettingsBlock>
        ) : rows.length === 0 ? (
          <SettingsBlock>
            <p className="text-foreground-alt/70 text-xs">
              {sessionsResource.loading
                ? 'Loading devices…'
                : 'No other devices yet.'}
            </p>
          </SettingsBlock>
        ) : (
          ordered.map((row) => (
            <SessionRow
              key={row.peerId}
              row={row}
              pending={actions.steps.get(row.peerId ?? '') === 'removing'}
              asking={
                isLocalSession(row) && actions.steps.has(row.peerId ?? '')
              }
              onAction={actions.handleRowAction}
              onUnlink={actions.handleUnlink}
              onCancel={actions.cancelUnlink}
            />
          ))
        )}
      </SettingsCard>
      {!isLocal && (
        <RevokeSessionDialog
          account={account}
          row={actions.revokeRow}
          retainStepUp={retainStepUp}
          onClose={() => actions.closeRevoke(actions.revokeRow?.peerId)}
          onConfirm={actions.handleConfirmRevoke}
        />
      )}
    </SettingsSection>
  )
}

// RevokeSessionDialog confirms signing a cloud session out. The dialog is open
// while row is set.
function RevokeSessionDialog({
  account,
  row,
  retainStepUp,
  onClose,
  onConfirm,
}: {
  account: Resource<Account>
  row: AccountSession | null
  retainStepUp: boolean
  onClose: () => void
  onConfirm: (credential: AuthCredential) => Promise<void>
}) {
  const description = 'It has to sign in again to use this account.'

  return (
    <AuthConfirmDialog
      open={!!row}
      onOpenChange={(next) => {
        if (!next) onClose()
      }}
      title={`Log out ${row?.label || 'this device'}?`}
      description={description}
      confirmLabel="Log out"
      intent={{
        kind: AccountEscalationIntentKind.AccountEscalationIntentKind_ACCOUNT_ESCALATION_INTENT_KIND_REVOKE_SESSION,
        title: 'Log out device',
        description,
        targetLabel: row?.label,
        targetPeerId: row?.peerId,
      }}
      onConfirm={onConfirm}
      account={account}
      retainAfterClose={retainStepUp}
    />
  )
}

// isLocalSession reports whether row is a session linked through the local
// provider.
function isLocalSession(row: AccountSession): boolean {
  return (
    row.kind ===
    AccountSessionKind.AccountSessionKind_ACCOUNT_SESSION_KIND_LOCAL_SESSION
  )
}

// describeSessionStatus summarizes when a session was last seen, paired, or
// created.
function describeSessionStatus(row: AccountSession): string {
  if (row.currentSession) {
    return row.label === 'This device' ? 'In use now' : 'This device'
  }
  if (row.lastSeenAt) return `Last seen ${row.lastSeenAt.toLocaleDateString()}`
  if (isLocalSession(row)) {
    return row.createdAt
      ? `Linked ${row.createdAt.toLocaleDateString()}`
      : 'Linked device'
  }
  return row.createdAt
    ? `Signed in ${row.createdAt.toLocaleDateString()}`
    : 'Signed in'
}

interface SessionRowProps {
  row: AccountSession
  pending: boolean
  // asking shows the question of a linked device, until it is unlinked.
  asking: boolean
  onAction: (row: AccountSession) => void
  onUnlink: (row: AccountSession) => Promise<void>
  onCancel: (row: AccountSession) => void
}

// SessionRow is one device: its name, when and where it was used, and the
// press that takes it off the account. The device in use has none.
function SessionRow({
  row,
  pending,
  asking,
  onAction,
  onUnlink,
  onCancel,
}: SessionRowProps) {
  const isLocalRow = isLocalSession(row)
  // The local provider stamps deviceType "linked", which says no more than the
  // list does. Cloud sessions carry a real platform ("web", "desktop").
  const platform = row.deviceType === 'linked' ? '' : row.deviceType
  const label = row.label || row.peerId || 'Device'
  const status = describeSessionStatus(row)
  const details = [platform, row.clientName, row.os, row.location]
    .filter(Boolean)
    .join(' · ')
  const actionLabel = isLocalRow ? 'Unlink' : 'Log out'

  return (
    <SettingsBlock>
      <div className="flex items-center justify-between gap-3">
        <div className="min-w-0 flex-1">
          <h3
            className="text-foreground truncate text-xs font-medium select-none"
            title={label}
          >
            {label}
          </h3>
          <p className="text-foreground-alt/70 mt-0.5 text-xs leading-relaxed text-pretty break-words">
            {row.currentSession ? (
              <>
                <span className="text-success">{status}</span>
                {details && ` · ${details}`}
              </>
            ) : (
              [status, details].filter(Boolean).join(' · ')
            )}
          </p>
        </div>
        {!row.currentSession && (
          <DashboardButton
            icon={
              asking ? undefined : isLocalRow ? (
                <LuUnlink aria-hidden className="size-3.5" />
              ) : (
                <LuLogOut aria-hidden className="size-3.5" />
              )
            }
            onClick={() => (asking ? onCancel(row) : onAction(row))}
            disabled={pending}
            className="w-24 justify-center"
            aria-expanded={isLocalRow ? asking : undefined}
            aria-label={asking ? 'Cancel' : `${actionLabel} ${label}`}
          >
            {asking ? 'Cancel' : actionLabel}
          </DashboardButton>
        )}
      </div>
      {asking && (
        <RowQuestion
          action={
            <CardButton
              rank="destructive"
              label={pending ? 'Unlinking…' : 'Unlink'}
              onClick={() => void onUnlink(row)}
              disabled={pending}
              className="w-24"
            />
          }
        >
          It stops syncing with this account and keeps the files it has.
        </RowQuestion>
      )}
    </SettingsBlock>
  )
}
