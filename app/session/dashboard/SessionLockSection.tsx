import { useCallback, useId, useState } from 'react'
import { LuLock, LuLockOpen } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import { useStreamingResource } from '@aptre/bldr-sdk/hooks/useStreamingResource.js'
import { useResourceValue } from '@aptre/bldr-sdk/hooks/useResource.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'
import { InfoCard } from '@s4wave/web/ui/InfoCard.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'
import { RadioOption } from '@s4wave/web/ui/RadioOption.js'
import { toast } from '@s4wave/web/ui/toast.js'
import { SessionLockMode } from '@s4wave/core/session/session.pb.js'

export interface SessionLockSectionProps {
  // embedded hides the section heading and outer wrapper when rendered inside
  // a parent CollapsibleSection.
  embedded?: boolean
}

// SessionLockSection displays session lock mode controls.
export function SessionLockSection({ embedded }: SessionLockSectionProps) {
  const sessionResource = SessionContext.useContext()
  const session = useResourceValue(sessionResource)
  const lockStateResource = useStreamingResource(
    sessionResource,
    (session, signal) => session.watchLockState({}, signal),
    [],
  )
  const lockState = lockStateResource.value
  const loading = !lockState

  const [selectedMode, setSelectedMode] = useState<'auto' | 'pin' | null>(null)
  const [changingPin, setChangingPin] = useState(false)
  const [pin, setPin] = useState('')
  const [confirmPin, setConfirmPin] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)

  const currentMode =
    lockState?.mode === SessionLockMode.PIN_ENCRYPTED ? 'pin' : 'auto'
  const displayMode = selectedMode ?? currentMode

  const handleSave = useCallback(async () => {
    const pinError = displayMode === 'pin' ? validatePin(pin, confirmPin) : null
    if (pinError) {
      setError(pinError)
      return
    }
    setError(null)
    setSaving(true)
    try {
      const mode =
        displayMode === 'pin'
          ? SessionLockMode.PIN_ENCRYPTED
          : SessionLockMode.AUTO_UNLOCK
      const pinBytes =
        displayMode === 'pin' ? new TextEncoder().encode(pin) : undefined
      await session?.setLockMode(mode, pinBytes)
      setSelectedMode(null)
      setChangingPin(false)
      setPin('')
      setConfirmPin('')
      toast.success(displayMode === 'pin' ? 'PIN saved' : 'PIN lock is off')
    } catch (err) {
      setError(
        err instanceof Error ? err.message : 'Failed to change lock mode',
      )
    } finally {
      setSaving(false)
    }
  }, [session, displayMode, pin, confirmPin])

  function handleCancel() {
    setSelectedMode(null)
    setChangingPin(false)
    setPin('')
    setConfirmPin('')
    setError(null)
  }

  const hasChanges =
    changingPin || (selectedMode !== null && selectedMode !== currentMode)
  const isPinMode = displayMode === 'pin'
  const needsPin = isPinMode && hasChanges

  const content = (
    <>
      {loading && (
        <LoadingInline label="Loading lock state" tone="muted" size="sm" />
      )}
      {!loading && (
        <div className="space-y-3">
          <div className="space-y-1.5">
            <RadioOption
              selected={displayMode === 'auto'}
              onSelect={() => setSelectedMode('auto')}
              icon={<LuLockOpen className="size-4" />}
              label="Auto-unlock"
              description="Anyone using this device can open this account."
            />
            <RadioOption
              selected={displayMode === 'pin'}
              onSelect={() => setSelectedMode('pin')}
              icon={<LuLock className="size-4" />}
              label="PIN lock"
              description="Asks for the PIN when the app starts and after Lock."
            />
          </div>

          {needsPin && (
            <>
              <PinFields
                pin={pin}
                confirmPin={confirmPin}
                onPinChange={setPin}
                onConfirmPinChange={setConfirmPin}
              />
              <p className="text-foreground-alt text-xs">
                If you forget the PIN, only your account password or a backup
                key can reset it.
              </p>
            </>
          )}

          {currentMode === 'pin' && !hasChanges && (
            <button
              type="button"
              onClick={() => setChangingPin(true)}
              className="text-foreground-alt hover:text-foreground text-xs transition-colors"
            >
              Change PIN
            </button>
          )}

          {error && <p className="text-destructive text-xs">{error}</p>}

          {hasChanges && (
            <div className="flex gap-2">
              <button
                type="button"
                onClick={() => void handleSave()}
                disabled={saving}
                className={cn(
                  'flex-1 rounded-md border py-1.5 text-sm transition-all',
                  'border-brand/30 bg-brand/10 hover:bg-brand/20',
                  'disabled:cursor-not-allowed disabled:opacity-50',
                )}
              >
                {saving ? 'Saving…' : 'Save'}
              </button>
              <button
                type="button"
                onClick={handleCancel}
                className={cn(
                  'flex-1 rounded-md border py-1.5 text-sm transition-all',
                  'border-foreground/10 hover:bg-foreground/5',
                )}
              >
                Cancel
              </button>
            </div>
          )}
        </div>
      )}
    </>
  )

  if (embedded) return content

  return (
    <section>
      <div className="mb-2 flex items-center justify-between">
        <h2 className="text-foreground flex items-center gap-1.5 text-xs font-medium select-none">
          <LuLock className="size-3.5" />
          Session Lock
        </h2>
      </div>
      <InfoCard>{content}</InfoCard>
    </section>
  )
}

// validatePin returns the message for an unusable PIN pair, or null when pin
// is acceptable and matches confirmPin.
function validatePin(pin: string, confirmPin: string): string | null {
  if (pin.length < 4) return 'PIN must be at least 4 digits'
  if (pin !== confirmPin) return 'PINs do not match'
  return null
}

interface PinFieldsProps {
  pin: string
  confirmPin: string
  onPinChange: (pin: string) => void
  onConfirmPinChange: (confirmPin: string) => void
}

// PinFields renders the PIN and confirm PIN inputs, marking a mismatch.
function PinFields({
  pin,
  confirmPin,
  onPinChange,
  onConfirmPinChange,
}: PinFieldsProps) {
  const pinId = useId()
  const confirmPinId = useId()

  return (
    <div className="space-y-2">
      <div>
        <label
          className="text-foreground-alt mb-1 block text-xs select-none"
          htmlFor={pinId}
        >
          PIN
        </label>
        <input
          id={pinId}
          type="password"
          value={pin}
          onChange={(e) => onPinChange(e.target.value)}
          placeholder="Enter PIN"
          className={cn(
            'border-foreground/20 bg-background/30 text-foreground placeholder:text-foreground-alt/60 w-full rounded-md border px-3 py-1.5 text-sm transition-colors outline-none',
            'focus:border-brand/50',
          )}
        />
      </div>
      <div>
        <label
          className="text-foreground-alt mb-1 block text-xs select-none"
          htmlFor={confirmPinId}
        >
          Confirm PIN
        </label>
        <input
          id={confirmPinId}
          type="password"
          value={confirmPin}
          onChange={(e) => onConfirmPinChange(e.target.value)}
          placeholder="Confirm PIN"
          className={cn(
            'border-foreground/20 bg-background/30 text-foreground placeholder:text-foreground-alt/60 w-full rounded-md border px-3 py-1.5 text-sm transition-colors outline-none',
            'focus:border-brand/50',
            confirmPin.length > 0 &&
              pin !== confirmPin &&
              'border-destructive/50',
          )}
        />
      </div>
    </div>
  )
}
