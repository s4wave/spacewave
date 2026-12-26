import {
  useCallback,
  useReducer,
  useState,
  type FormEvent,
  type ReactNode,
} from 'react'
import { LuCheck, LuDownload } from 'react-icons/lu'
import {
  useResourceValue,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'

import { useSessionOnboardingState } from '@s4wave/app/session/setup/local-session-onboarding-context.js'
import { SessionLockMode } from '@s4wave/core/session/session.pb.js'
import type { Account } from '@s4wave/sdk/account/account.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import { downloadPemFile } from '@s4wave/web/download.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { CardButton } from '@s4wave/web/ui/CardButton.js'
import { Field } from '@s4wave/web/ui/Field.js'
import {
  SettingsBlock,
  SettingsCard,
  SettingsChoice,
  SettingsChoices,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'
import { toast } from '@s4wave/web/ui/toast.js'

// SetupTask is one thing to set up: its name and what it is for, over the
// controls that do it. A finished task keeps its name and a mark.
function SetupTask({
  title,
  description,
  done,
  children,
}: {
  title: string
  description?: string
  done?: boolean
  children?: ReactNode
}) {
  return (
    <SettingsBlock>
      <div className="flex items-center justify-between gap-3">
        <h3 className="text-foreground text-xs font-medium select-none">
          {title}
        </h3>
        {done && (
          <span className="text-success flex items-center gap-1 text-xs">
            <LuCheck aria-hidden className="size-3.5" />
            Done
          </span>
        )}
      </div>
      {!done && description && (
        <p className="text-foreground-alt/70 mt-0.5 text-xs leading-relaxed">
          {description}
        </p>
      )}
      {!done && children && <div className="mt-3">{children}</div>}
    </SettingsBlock>
  )
}

// BackupKeyTask downloads a key that recovers the account without its password.
function BackupKeyTask({
  account,
  done,
  onDone,
}: {
  account: Account | null | undefined
  done: boolean
  onDone: () => void
}) {
  const [password, setPassword] = useState('')
  const [downloading, setDownloading] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const handleSubmit = useCallback(
    async (event: FormEvent) => {
      event.preventDefault()
      if (!account || !password || downloading) return
      setDownloading(true)
      setError(null)
      try {
        const resp = await account.generateBackupKey({
          credential: { credential: { case: 'password', value: password } },
        })
        if (!resp.pemData?.length) throw new Error('The backup key was empty')
        downloadPemFile(resp.pemData)
        setPassword('')
        onDone()
        toast.success('Backup key downloaded')
      } catch (err) {
        setError(
          err instanceof Error ? err.message : 'Could not make a backup key',
        )
      } finally {
        setDownloading(false)
      }
    },
    [account, password, downloading, onDone],
  )

  return (
    <SetupTask
      title="Backup key"
      description="Gets you back in if you lose your password."
      done={done}
    >
      <form onSubmit={(event) => void handleSubmit(event)}>
        <Field
          label="Account password"
          type="password"
          autoComplete="current-password"
          value={password}
          onChange={(e) => setPassword(e.target.value)}
          error={error}
          action={
            <CardButton
              type="submit"
              size="page"
              icon={<LuDownload aria-hidden />}
              label={downloading ? 'Preparing…' : 'Download'}
              disabled={downloading || !account || !password}
            />
          }
        />
      </form>
    </SetupTask>
  )
}

// LockDraft is the lock a person is choosing before they save it.
interface LockDraft {
  mode: 'auto' | 'pin'
  pin: string
  confirmPin: string
  error: string | null
}

const initialLockDraft: LockDraft = {
  mode: 'auto',
  pin: '',
  confirmPin: '',
  error: null,
}

// lockReducer applies one edit. Any edit clears the last error.
function lockReducer(state: LockDraft, edit: Partial<LockDraft>): LockDraft {
  return { ...state, error: null, ...edit }
}

// pinError returns why the typed PIN cannot be saved, or null.
function pinError({ mode, pin, confirmPin }: LockDraft): string | null {
  if (mode === 'auto') return null
  if (pin.length < 4) return 'Use at least 4 digits'
  if (pin !== confirmPin) return 'The PINs do not match'
  return null
}

// SessionLockTask chooses whether this device asks for a PIN.
function SessionLockTask({
  session,
  done,
  onDone,
}: {
  session: Session | undefined
  done: boolean
  onDone: () => void
}) {
  const [draft, edit] = useReducer(lockReducer, initialLockDraft)
  const [saving, setSaving] = useState(false)
  const isPin = draft.mode === 'pin'

  const handleSubmit = useCallback(
    async (event: FormEvent) => {
      event.preventDefault()
      if (saving) return
      const invalid = pinError(draft)
      if (invalid) {
        edit({ error: invalid })
        return
      }
      setSaving(true)
      try {
        if (draft.mode === 'pin') {
          await session?.setLockMode(
            SessionLockMode.PIN_ENCRYPTED,
            new TextEncoder().encode(draft.pin),
          )
        } else {
          await session?.setLockMode(SessionLockMode.AUTO_UNLOCK, undefined)
        }
        onDone()
        toast.success(draft.mode === 'pin' ? 'PIN saved' : 'Auto-unlock kept')
      } catch (err) {
        edit({
          error:
            err instanceof Error ? err.message : 'Could not change the lock',
        })
      } finally {
        setSaving(false)
      }
    },
    [draft, saving, session, onDone],
  )

  if (done) return <SetupTask title="Session lock" done />

  return (
    <form onSubmit={(event) => void handleSubmit(event)}>
      <SetupTask title="Session lock" />
      <SettingsChoices label="Session lock">
        <SettingsChoice
          selected={!isPin}
          onSelect={() => edit({ mode: 'auto' })}
          label="Auto-unlock"
          description="Anyone using this device can open this account."
        />
        <SettingsChoice
          selected={isPin}
          onSelect={() => edit({ mode: 'pin' })}
          label="PIN lock"
          description="Asks for the PIN when the app starts and after Lock."
        />
      </SettingsChoices>
      <SettingsBlock>
        {isPin && (
          <div className="mb-3 space-y-2">
            <div className="grid grid-cols-2 gap-2">
              <Field
                label="PIN"
                type="password"
                autoComplete="new-password"
                value={draft.pin}
                onChange={(e) => edit({ pin: e.target.value })}
              />
              <Field
                label="Confirm PIN"
                type="password"
                autoComplete="new-password"
                value={draft.confirmPin}
                onChange={(e) => edit({ confirmPin: e.target.value })}
              />
            </div>
            <p className="text-foreground-alt/70 text-xs leading-relaxed">
              If you forget the PIN, only your password or a backup key can
              reset it.
            </p>
          </div>
        )}
        {draft.error && (
          <p role="alert" className="text-destructive mb-3 text-xs">
            {draft.error}
          </p>
        )}
        <CardButton
          type="submit"
          size="page"
          label={saving ? 'Saving…' : isPin ? 'Set PIN' : 'Keep auto-unlock'}
          disabled={saving}
        />
      </SettingsBlock>
    </form>
  )
}

// SecureAccountSection offers the backup key and the session lock on a new
// account's home page, until both are done.
export function SecureAccountSection({
  accountResource,
  session,
}: {
  accountResource?: Resource<Account | null>
  session?: Session
}) {
  const { onboarding, markBackupComplete, markLockComplete } =
    useSessionOnboardingState()
  if (onboarding.backupComplete && onboarding.lockComplete) return null

  return (
    <SettingsSection title="Secure your account">
      <SettingsCard>
        <BackupKeyTask
          account={accountResource?.value}
          done={onboarding.backupComplete}
          onDone={markBackupComplete}
        />
        <SessionLockTask
          session={session}
          done={onboarding.lockComplete}
          onDone={markLockComplete}
        />
      </SettingsCard>
    </SettingsSection>
  )
}

// CreateOrgSection names and creates an organization from a new cloud
// account's home page.
export function CreateOrgSection() {
  const session = useResourceValue(SessionContext.useContext())
  const [name, setName] = useState('')
  const [creating, setCreating] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [created, setCreated] = useState('')

  const handleSubmit = useCallback(
    async (event: FormEvent) => {
      event.preventDefault()
      const trimmed = name.trim()
      if (!session || !trimmed || creating) return
      setCreating(true)
      setError(null)
      try {
        await session.spacewave.createOrganization(trimmed)
        setCreated(trimmed)
        toast.success('Organization created')
      } catch (err) {
        setError(
          err instanceof Error
            ? err.message
            : 'Could not create the organization',
        )
      } finally {
        setCreating(false)
      }
    },
    [session, name, creating],
  )

  return (
    <SettingsSection title="Create an organization">
      <SettingsCard>
        {created ? (
          <SetupTask title={created} done />
        ) : (
          <SettingsBlock>
            <form onSubmit={(event) => void handleSubmit(event)}>
              <Field
                label="Name"
                autoComplete="organization"
                value={name}
                onChange={(e) => setName(e.target.value)}
                error={error}
                hint="Share Spaces with a team."
                action={
                  <CardButton
                    type="submit"
                    size="page"
                    label={creating ? 'Creating…' : 'Create'}
                    disabled={creating || !name.trim()}
                  />
                }
              />
            </form>
          </SettingsBlock>
        )}
      </SettingsCard>
    </SettingsSection>
  )
}
