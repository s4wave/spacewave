import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { LuPlus, LuSend, LuStar, LuTrash2 } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import {
  SettingsBlock,
  SettingsCard,
  SettingsSection,
} from '@s4wave/web/ui/SettingsSection.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { CardButton } from '@s4wave/web/ui/CardButton.js'
import { Field } from '@s4wave/web/ui/Field.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'
import { useEmailManagement } from '@s4wave/web/hooks/useEmailManagement.js'
import type { EmailInfo } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'

import { RowQuestion } from './RowQuestion.js'

// EmailSection lets the user manage the account's email list after onboarding.
// It mirrors the add / verify / set-primary / remove surface exposed by the
// onboarding VerifyEmailPage, rendered with the SessionDetails design tokens.
export function EmailSection() {
  const {
    emails,
    loading,
    verifyingEmail,
    code,
    setCode,
    retryAfter,
    sendingCode,
    verifyingCode,
    addingEmail,
    removingEmail,
    settingPrimary,
    sendCode,
    verifyCode,
    addEmail,
    removeEmail,
    setPrimaryEmail,
  } = useEmailManagement()
  const verifiedCount = useMemo(
    () => emails?.filter((e) => e.verified).length ?? 0,
    [emails],
  )

  const [primaryPromptFor, setPrimaryPromptFor] = useState<string | null>(null)
  const handleSetPrimary = useCallback(
    async (email: string) => {
      const ok = await setPrimaryEmail(email)
      if (ok) setPrimaryPromptFor(null)
    },
    [setPrimaryEmail],
  )

  const [addOpen, setAddOpen] = useState(false)
  const [newEmail, setNewEmail] = useState('')
  const [addError, setAddError] = useState<string | null>(null)
  const focusEmailRef = useRef<string | null>(null)
  const rowRefs = useRef(new Map<string, HTMLDivElement>())

  const registerRowRef = useCallback(
    (addr: string, node: HTMLDivElement | null) => {
      if (node) {
        rowRefs.current.set(addr, node)
      } else {
        rowRefs.current.delete(addr)
      }
    },
    [],
  )

  useEffect(() => {
    const addr = focusEmailRef.current
    if (!addr || !emails) return
    const row = rowRefs.current.get(addr)
    if (!row) return
    focusEmailRef.current = null
    row.scrollIntoView({ block: 'nearest', behavior: 'smooth' })
    const btn = row.querySelector<HTMLButtonElement>('button')
    btn?.focus()
  }, [emails])

  const handleAddEmail = useCallback(async () => {
    const value = newEmail.trim()
    if (!isValidEmail(value)) {
      setAddError('Enter a valid email address')
      return
    }
    setAddError(null)
    const ok = await addEmail(value)
    if (!ok) {
      setAddError('Failed to add email')
      return
    }
    setNewEmail('')
    setAddOpen(false)
    focusEmailRef.current = value
  }, [addEmail, newEmail])

  const handleVerifyCode = useCallback(async () => {
    if (code.length !== 6) return
    await verifyCode()
  }, [verifyCode, code])

  const closeAdd = () => {
    setAddOpen(false)
    setNewEmail('')
    setAddError(null)
  }

  return (
    <SettingsSection
      title="Email"
      action={
        !addOpen &&
        emails && (
          <DashboardButton
            icon={<LuPlus aria-hidden className="size-3.5" />}
            onClick={() => setAddOpen(true)}
          >
            Add email
          </DashboardButton>
        )
      }
    >
      <SettingsCard>
        {!emails?.length && !addOpen && (
          <SettingsBlock>
            <p className="text-foreground-alt/70 text-xs">
              {loading || !emails ? 'Loading emails…' : 'No email yet.'}
            </p>
          </SettingsBlock>
        )}
        {emails?.map((email) => (
          <EmailRow
            key={email.email}
            email={email}
            verifiedCount={verifiedCount}
            removing={removingEmail === email.email}
            sendingCode={sendingCode === email.email}
            verifying={verifyingEmail === email.email}
            verifyingCode={verifyingCode}
            code={verifyingEmail === email.email ? code : ''}
            retryAfter={verifyingEmail === email.email ? retryAfter : 0}
            settingPrimary={settingPrimary === email.email}
            primaryConfirmOpen={primaryPromptFor === email.email}
            onCodeChange={setCode}
            onSendCode={sendCode}
            onVerifyCode={handleVerifyCode}
            onRemove={removeEmail}
            onRequestPrimary={() => setPrimaryPromptFor(email.email ?? null)}
            onCancelPrimary={() => setPrimaryPromptFor(null)}
            onSetPrimary={handleSetPrimary}
            registerRef={registerRowRef}
          />
        ))}
        {addOpen && (
          <AddEmailForm
            value={newEmail}
            error={addError}
            adding={addingEmail}
            onCancel={closeAdd}
            onChange={(value) => {
              setNewEmail(value)
              if (addError) setAddError(null)
            }}
            onSubmit={handleAddEmail}
          />
        )}
      </SettingsCard>
    </SettingsSection>
  )
}

function isValidEmail(value: string): boolean {
  if (!value) return false
  // Minimal shape check: one @, a dot in the domain, no whitespace.
  return /^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(value)
}

// AddEmailForm takes a new address as the card's last row and mails it a code.
function AddEmailForm({
  value,
  error,
  adding,
  onCancel,
  onChange,
  onSubmit,
}: {
  value: string
  error: string | null
  adding: boolean
  onCancel: () => void
  onChange: (value: string) => void
  onSubmit: () => Promise<unknown>
}) {
  const focusOnOpen = useCallback((node: HTMLInputElement | null) => {
    node?.focus()
  }, [])
  const canSubmit = !adding && isValidEmail(value.trim())

  return (
    <SettingsBlock>
      <form
        onSubmit={(event) => {
          event.preventDefault()
          if (canSubmit) void onSubmit()
        }}
        onKeyDown={(event) => {
          if (event.key !== 'Escape') return
          event.preventDefault()
          event.stopPropagation()
          onCancel()
        }}
      >
        <Field
          ref={focusOnOpen}
          label="New email"
          type="email"
          autoComplete="email"
          value={value}
          onChange={(e) => onChange(e.target.value)}
          disabled={adding}
          error={error}
        />
        <div className="mt-3 flex justify-end gap-2">
          <CardButton
            rank="quiet"
            label="Cancel"
            onClick={onCancel}
            disabled={adding}
          />
          <CardButton
            type="submit"
            rank="primary"
            icon={adding && <Spinner size="sm" />}
            label={adding ? 'Sending…' : 'Send code'}
            disabled={!canSubmit}
          />
        </div>
      </form>
    </SettingsBlock>
  )
}

// EmailRow renders one email entry in the SessionDetails card style.
function EmailRow({
  email,
  verifiedCount,
  removing,
  sendingCode,
  verifying,
  verifyingCode,
  code,
  retryAfter,
  settingPrimary,
  primaryConfirmOpen,
  onCodeChange,
  onSendCode,
  onVerifyCode,
  onRemove,
  onRequestPrimary,
  onCancelPrimary,
  onSetPrimary,
  registerRef,
}: {
  email: EmailInfo
  verifiedCount: number
  removing: boolean
  sendingCode: boolean
  verifying: boolean
  verifyingCode: boolean
  code: string
  retryAfter: number
  settingPrimary: boolean
  primaryConfirmOpen: boolean
  onCodeChange: (code: string) => void
  onSendCode: (email: string) => Promise<unknown>
  onVerifyCode: () => Promise<unknown>
  onRemove: (email: string) => Promise<unknown>
  onRequestPrimary: () => void
  onCancelPrimary: () => void
  onSetPrimary: (email: string) => Promise<unknown>
  registerRef: (addr: string, node: HTMLDivElement | null) => void
}) {
  const addr = email.email ?? ''
  const verified = email.verified ?? false
  const primary = email.primary ?? false
  const canSetPrimary = verified && !primary

  return (
    <div ref={(node) => registerRef(addr, node)}>
      <SettingsBlock>
        <h3
          className="text-foreground truncate text-xs font-medium"
          title={addr}
        >
          {addr}
        </h3>
        <div className="mt-0.5 flex flex-wrap items-center gap-x-3 gap-y-1">
          <p
            className={cn(
              'text-xs leading-relaxed',
              verified ? 'text-foreground-alt/70' : 'text-warning',
            )}
          >
            {emailStatus(verified, primary)}
          </p>
          <EmailRowActions
            addr={addr}
            verified={verified}
            verifying={verifying}
            canRemove={
              !primary &&
              !primaryConfirmOpen &&
              !(verified && verifiedCount <= 1)
            }
            removing={removing}
            sendingCode={sendingCode}
            verifyingCode={verifyingCode}
            settingPrimary={settingPrimary}
            canSetPrimary={canSetPrimary}
            askingPrimary={primaryConfirmOpen}
            onSendCode={onSendCode}
            onRemove={onRemove}
            onRequestPrimary={onRequestPrimary}
            onCancelPrimary={onCancelPrimary}
          />
        </div>
        {canSetPrimary && primaryConfirmOpen && (
          <RowQuestion
            action={
              <CardButton
                rank="primary"
                icon={settingPrimary && <Spinner size="sm" />}
                label={settingPrimary ? 'Updating…' : 'Make primary'}
                disabled={settingPrimary}
                onClick={() => void onSetPrimary(addr)}
              />
            }
          >
            Billing and notifications will go here.
          </RowQuestion>
        )}
        {verifying && !verified && (
          <VerifyCodePanel
            addr={addr}
            code={code}
            sendingCode={sendingCode}
            verifyingCode={verifyingCode}
            retryAfter={retryAfter}
            onCodeChange={onCodeChange}
            onSendCode={onSendCode}
            onVerifyCode={onVerifyCode}
          />
        )}
      </SettingsBlock>
    </div>
  )
}

// emailStatus says what an address can be used for.
function emailStatus(verified: boolean, primary: boolean): string {
  const state = verified ? 'Verified' : 'Not verified'
  return primary ? `Primary · ${state}` : state
}

// EmailRowActions holds the presses that work on an address in its state. The
// primary address and the only verified one cannot be removed, so they offer
// no Remove.
function EmailRowActions({
  addr,
  verified,
  verifying,
  canRemove,
  removing,
  sendingCode,
  verifyingCode,
  settingPrimary,
  canSetPrimary,
  askingPrimary,
  onSendCode,
  onRemove,
  onRequestPrimary,
  onCancelPrimary,
}: {
  addr: string
  verified: boolean
  verifying: boolean
  canRemove: boolean
  removing: boolean
  sendingCode: boolean
  verifyingCode: boolean
  settingPrimary: boolean
  canSetPrimary: boolean
  // askingPrimary turns the press that opened the question into Cancel.
  askingPrimary: boolean
  onSendCode: (email: string) => Promise<unknown>
  onRemove: (email: string) => Promise<unknown>
  onRequestPrimary: () => void
  onCancelPrimary: () => void
}) {
  const busy = removing || sendingCode || verifyingCode || settingPrimary

  return (
    <div className="ml-auto flex shrink-0 items-center gap-1">
      {!verified && !verifying && (
        <DashboardButton
          icon={
            sendingCode ? (
              <Spinner size="sm" />
            ) : (
              <LuSend aria-hidden className="size-3.5" />
            )
          }
          disabled={busy}
          onClick={() => void onSendCode(addr)}
        >
          {sendingCode ? 'Sending…' : 'Send code'}
        </DashboardButton>
      )}
      {canSetPrimary && (
        <DashboardButton
          icon={
            askingPrimary ? undefined : (
              <LuStar aria-hidden className="size-3.5" />
            )
          }
          disabled={busy}
          aria-expanded={askingPrimary}
          onClick={askingPrimary ? onCancelPrimary : onRequestPrimary}
        >
          {askingPrimary ? 'Cancel' : 'Make primary'}
        </DashboardButton>
      )}
      {canRemove && (
        <DashboardButton
          icon={
            removing ? (
              <Spinner size="sm" />
            ) : (
              <LuTrash2 aria-hidden className="size-3.5" />
            )
          }
          disabled={busy}
          aria-label={`Remove ${addr}`}
          onClick={() => void onRemove(addr)}
        >
          Remove
        </DashboardButton>
      )}
    </div>
  )
}

// VerifyCodePanel takes the 6-digit code mailed to addr.
function VerifyCodePanel({
  addr,
  code,
  sendingCode,
  verifyingCode,
  retryAfter,
  onCodeChange,
  onSendCode,
  onVerifyCode,
}: {
  addr: string
  code: string
  sendingCode: boolean
  verifyingCode: boolean
  retryAfter: number
  onCodeChange: (code: string) => void
  onSendCode: (email: string) => Promise<unknown>
  onVerifyCode: () => Promise<unknown>
}) {
  const focusOnOpen = useCallback((node: HTMLInputElement | null) => {
    node?.focus()
  }, [])
  const canVerify = !verifyingCode && code.length === 6

  return (
    <form
      className="mt-3 space-y-2"
      onSubmit={(event) => {
        event.preventDefault()
        if (canVerify) void onVerifyCode()
      }}
    >
      <Field
        ref={focusOnOpen}
        label="6-digit code from your inbox"
        aria-label={`Verification code for ${addr}`}
        variant="mono"
        inputMode="numeric"
        autoComplete="one-time-code"
        maxLength={6}
        value={code}
        onChange={(e) => onCodeChange(e.target.value.replace(/\D/g, ''))}
        action={
          <CardButton
            type="submit"
            size="page"
            rank="primary"
            label={verifyingCode ? 'Verifying…' : 'Verify'}
            disabled={!canVerify}
          />
        }
      />
      <CardButton
        rank="quiet"
        label={
          sendingCode
            ? 'Sending…'
            : retryAfter > 0
              ? `Send again in ${retryAfter}s`
              : 'Send again'
        }
        className="-ml-3"
        disabled={sendingCode || verifyingCode || retryAfter > 0}
        onClick={() => void onSendCode(addr)}
      />
    </form>
  )
}
