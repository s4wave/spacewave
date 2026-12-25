import { useId, useState, type ReactNode } from 'react'
import {
  LuArrowRight,
  LuCheck,
  LuChevronDown,
  LuDownload,
  LuLock,
  LuLockOpen,
  LuShieldCheck,
} from 'react-icons/lu'

import AnimatedLogo from '@s4wave/app/landing/AnimatedLogo.js'
import { cn } from '@s4wave/web/style/utils.js'
import { RadioOption } from '@s4wave/web/ui/RadioOption.js'
import { CredentialProofInput } from '@s4wave/web/ui/credential/CredentialProofInput.js'
import { inputClass } from '@s4wave/web/ui/credential/credential-proof-classes.js'
import { useCredentialProof } from '@s4wave/web/ui/credential/useCredentialProof.js'

import type { SetupWizardState } from './useSetupWizard.js'

const setupActionButtonClass = cn(
  'group w-full rounded-md border transition-all duration-300',
  'border-brand/30 bg-brand/10 hover:bg-brand/20',
  'disabled:cursor-not-allowed disabled:opacity-50',
  'flex h-10 items-center justify-center gap-2',
)

// SetupSteps is the page after a person picks where their data lives. It shows
// the caller's summary card, then the backup key and PIN lock steps, of which
// one is open at a time, and a press that leaves setup.
export function SetupSteps({
  wiz,
  title,
  detail,
  provesIdentity,
  onContinue,
  children,
}: {
  wiz: SetupWizardState
  title: string
  detail: string
  // provesIdentity asks for the account's credential before a backup key.
  provesIdentity: boolean
  onContinue: () => void
  children: ReactNode
}) {
  const [expanded, setExpanded] = useState<'backup' | 'pin' | null>(null)
  const cardProps = (card: 'backup' | 'pin') => ({
    wiz,
    expanded: expanded === card,
    onToggle: () => setExpanded(expanded === card ? null : card),
    onDone: () => setExpanded(null),
  })

  return (
    <div className="bg-background-landing relative flex flex-1 flex-col items-center overflow-y-auto p-6 outline-none md:p-10">
      <div className="relative z-10 my-auto flex w-full max-w-lg flex-col gap-4">
        <div className="flex flex-col items-center gap-2">
          <AnimatedLogo followMouse={false} />
          <h1 className="mt-2 text-xl font-semibold tracking-wide">{title}</h1>
          <p className="text-foreground-alt text-center text-sm">{detail}</p>
        </div>

        {children}

        <BackupKeyCard
          {...cardProps('backup')}
          provesIdentity={provesIdentity}
        />
        <PinLockCard {...cardProps('pin')} />

        <button
          type="button"
          onClick={onContinue}
          className={cn(
            'flex w-full cursor-pointer items-center justify-center gap-2 rounded-md border px-5 py-2.5 text-sm font-medium transition-all duration-300 select-none',
            'border-brand bg-brand/10 text-foreground hover:bg-brand/20',
          )}
        >
          Continue to app
          <LuArrowRight className="size-4" />
        </button>
      </div>
    </div>
  )
}

interface SetupCardProps {
  wiz: SetupWizardState
  expanded: boolean
  onToggle: () => void
  onDone: () => void
}

// CollapsibleSetupCard renders a setup step card with a toggle header showing
// the step's done state, and the body when expanded.
function CollapsibleSetupCard({
  done,
  expanded,
  onToggle,
  icon,
  title,
  subtitle,
  doneSubtitle,
  children,
}: {
  done: boolean
  expanded: boolean
  onToggle: () => void
  icon: ReactNode
  title: string
  subtitle: string
  doneSubtitle: string
  children: ReactNode
}) {
  return (
    <div className="bg-background-get-started overflow-hidden rounded-lg border shadow-lg backdrop-blur-sm">
      <button
        type="button"
        onClick={onToggle}
        className="flex w-full items-center gap-3 p-4"
      >
        <div
          className={cn(
            'flex size-8 shrink-0 items-center justify-center rounded-lg',
            done ? 'bg-brand/20' : 'bg-brand/10',
          )}
        >
          {done ? <LuCheck className="text-brand size-4" /> : icon}
        </div>
        <div className="flex-1 text-left">
          <h3 className="text-foreground text-sm font-medium">{title}</h3>
          {done ? (
            <p className="text-brand text-xs">{doneSubtitle}</p>
          ) : (
            <p className="text-foreground-alt text-xs">{subtitle}</p>
          )}
        </div>
        <LuChevronDown
          className={cn(
            'text-foreground-alt size-4 shrink-0 transition-transform duration-200',
            expanded && 'rotate-180',
          )}
        />
      </button>
      {expanded && (
        <div className="space-y-3 border-t px-4 pt-3 pb-4">{children}</div>
      )}
    </div>
  )
}

// BackupKeyCard downloads a backup key and calls onDone once it is saved. With
// provesIdentity the person enters the account's password or an existing key
// first. Without it the person chooses the password that protects the new key.
function BackupKeyCard({
  wiz,
  expanded,
  onToggle,
  onDone,
  provesIdentity,
}: SetupCardProps & { provesIdentity: boolean }) {
  const cred = useCredentialProof()
  const handlePemDownloaded = async () => {
    const ok = await wiz.handleDownloadPem(cred.pemData ?? undefined)
    if (ok) onDone()
  }

  return (
    <CollapsibleSetupCard
      done={wiz.backupComplete}
      expanded={expanded}
      onToggle={onToggle}
      icon={<LuShieldCheck className="text-brand size-4" />}
      title="Download a backup key"
      subtitle="Opens your account. It holds no files."
      doneSubtitle="Backup key saved"
    >
      <p className="text-foreground-alt text-xs leading-relaxed">
        {provesIdentity
          ? 'A backup key gives you a second way to recover your account. Verify your identity to generate one.'
          : 'Choose a recovery password and download a backup key so you have two ways to recover this local account later.'}
      </p>
      {provesIdentity ? (
        <CredentialProofInput
          password={wiz.password}
          onPasswordChange={wiz.setPassword}
          pemFileName={cred.pemFileName}
          onFileChange={cred.handleFileChange}
          fileInputRef={cred.fileInputRef}
          pemLabel="Existing backup key"
        />
      ) : (
        <CredentialProofInput
          password={wiz.password}
          onPasswordChange={wiz.setPassword}
          showPem={false}
          passwordLabel="Recovery password"
          passwordPlaceholder="Choose a password for recovery"
        />
      )}
      <button
        type="button"
        onClick={() => void handlePemDownloaded()}
        disabled={
          wiz.downloading ||
          !wiz.accountReady ||
          (!wiz.password && !cred.pemData)
        }
        className={setupActionButtonClass}
      >
        <LuDownload className="text-foreground size-4" />
        <span className="text-foreground text-sm">
          {wiz.downloading ? 'Generating key…' : 'Download backup .pem'}
        </span>
      </button>
      {wiz.error && <p className="text-destructive text-xs">{wiz.error}</p>}
    </CollapsibleSetupCard>
  )
}

// PinFields collects and confirms the PIN, flagging a confirmation mismatch.
function PinFields({ wiz }: { wiz: SetupWizardState }) {
  const pinInputId = useId()
  const confirmPinInputId = useId()

  return (
    <div className="space-y-3">
      <div>
        <label
          htmlFor={pinInputId}
          className="text-foreground-alt mb-1.5 block text-xs select-none"
        >
          PIN
        </label>
        <input
          id={pinInputId}
          type="password"
          value={wiz.pin}
          onChange={(e) => wiz.setPin(e.target.value)}
          placeholder="Enter PIN"
          className={inputClass}
        />
      </div>
      <div>
        <label
          htmlFor={confirmPinInputId}
          className="text-foreground-alt mb-1.5 block text-xs select-none"
        >
          Confirm PIN
        </label>
        <input
          id={confirmPinInputId}
          type="password"
          value={wiz.confirmPin}
          onChange={(e) => wiz.setConfirmPin(e.target.value)}
          placeholder="Confirm PIN"
          className={cn(
            inputClass,
            wiz.confirmPin.length > 0 &&
              wiz.pin !== wiz.confirmPin &&
              'border-destructive/50',
          )}
        />
      </div>
    </div>
  )
}

// PinLockCard chooses between auto-unlock and a PIN lock. onDone collapses the
// card once the lock mode is saved. A refused save keeps the card open, because
// the card shows the error.
function PinLockCard({ wiz, expanded, onToggle, onDone }: SetupCardProps) {
  const handleFinishLock = async () => {
    const ok = await wiz.handleFinishLock()
    if (ok) onDone()
  }

  return (
    <CollapsibleSetupCard
      done={wiz.lockComplete}
      expanded={expanded}
      onToggle={onToggle}
      icon={<LuLock className="text-brand size-4" />}
      title="Set a PIN lock"
      subtitle="Require a PIN each time you open the app"
      doneSubtitle="Unlock mode saved"
    >
      <div className="space-y-2">
        <RadioOption
          selected={wiz.lockMode === 'auto'}
          onSelect={() => wiz.setLockMode('auto')}
          icon={<LuLockOpen className="size-4" />}
          label="Auto-unlock"
          description="Anyone using this device can open this account."
        />
        <RadioOption
          selected={wiz.lockMode === 'pin'}
          onSelect={() => wiz.setLockMode('pin')}
          icon={<LuLock className="size-4" />}
          label="PIN lock"
          description="Asks for the PIN when the app starts and after Lock."
        />
      </div>
      {wiz.lockMode === 'pin' && (
        <>
          <PinFields wiz={wiz} />
          <p className="text-foreground-alt text-xs">
            If you forget the PIN, only your account password or a backup key
            can reset it.
          </p>
        </>
      )}
      {wiz.error && <p className="text-destructive text-xs">{wiz.error}</p>}
      <button
        type="button"
        onClick={() => void handleFinishLock()}
        disabled={wiz.saving}
        className={setupActionButtonClass}
      >
        <span className="text-foreground text-sm">
          {wiz.saving ? 'Saving…' : 'Set lock mode'}
        </span>
        {!wiz.saving && <LuArrowRight className="text-foreground-alt size-4" />}
      </button>
    </CollapsibleSetupCard>
  )
}
