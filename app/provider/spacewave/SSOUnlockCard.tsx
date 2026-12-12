import { useCallback } from 'react'
import { LuArrowLeft, LuCheck, LuLock } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'

import {
  AuthCard,
  AuthPrimaryActionButton,
  AuthSecondaryActionButton,
  ProviderIcon,
} from './auth-flow-shared.js'
import { authInputClassName, getProviderLabel } from './auth-flow-utils.js'

export interface SSOUnlockCardProps {
  provider: string
  email?: string
  username?: string
  pin: string
  pinError: string
  busy: boolean
  onPinChange: (value: string) => void
  onSubmit: () => void
  onCancel: () => void
  cancelLabel?: string
}

const UNLOCK_HIGHLIGHTS = ['End-to-end encrypted', 'Local-first', 'Open source']

// SSOUnlockCard renders the post-SSO PIN unlock card. The card mirrors
// SSOConfirmPage's provider context header, AuthCard wrapper, and trust-signal
// row so the signed-in identity flow stays visually continuous with the signup
// flow.
export function SSOUnlockCard(props: SSOUnlockCardProps) {
  const {
    provider,
    email,
    username,
    pin,
    pinError,
    busy,
    onPinChange,
    onSubmit,
    onCancel,
    cancelLabel = 'Back to login',
  } = props
  const providerLabel = getProviderLabel(provider)
  const handlePinRef = useCallback((node: HTMLInputElement | null) => {
    node?.focus()
  }, [])

  return (
    <div className="flex flex-col gap-4">
      <AuthCard>
        <div className="mb-4 flex items-center gap-3">
          <div className="bg-brand/10 flex size-10 items-center justify-center rounded-lg">
            <ProviderIcon provider={provider} className="size-5" />
          </div>
          <div className="flex min-w-0 flex-col">
            <h2 className="text-foreground text-sm font-semibold">
              Signing in with {providerLabel}
            </h2>
            {username && (
              <p className="text-foreground truncate text-xs font-medium">
                {username}
              </p>
            )}
            {email && (
              <p className="text-foreground-alt truncate text-xs">{email}</p>
            )}
          </div>
        </div>

        <div className="flex flex-col gap-4">
          <label className="flex flex-col gap-1.5">
            <span className="text-foreground-alt flex items-center gap-1.5 text-xs select-none">
              <LuLock className="size-3.5" />
              PIN
            </span>
            <input
              ref={handlePinRef}
              id="sso-unlock-pin"
              type="password"
              value={pin}
              onChange={(e) => onPinChange(e.target.value)}
              placeholder="Enter your PIN"
              disabled={busy}
              className={cn(
                authInputClassName,
                pinError && 'border-destructive/50',
              )}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && !busy) {
                  e.preventDefault()
                  onSubmit()
                }
              }}
            />
            {pinError ? (
              <p className="text-destructive text-xs">{pinError}</p>
            ) : (
              <p className="text-foreground-alt/50 text-xs">
                The PIN you set when this account was created.
              </p>
            )}
          </label>
          <AuthPrimaryActionButton
            onClick={onSubmit}
            disabled={busy || !pin}
            icon={<LuLock className="text-foreground size-4" />}
          >
            Unlock and continue
          </AuthPrimaryActionButton>
          <AuthSecondaryActionButton
            onClick={onCancel}
            className="hover:text-brand flex items-center justify-center gap-1.5"
          >
            <LuArrowLeft className="size-3" />
            {cancelLabel}
          </AuthSecondaryActionButton>
        </div>
      </AuthCard>

      <div className="text-foreground-alt flex flex-wrap items-center justify-center gap-x-6 gap-y-1 text-xs">
        {UNLOCK_HIGHLIGHTS.map((text) => (
          <span key={text} className="flex items-center gap-1.5">
            <LuCheck className="text-brand size-3.5" />
            {text}
          </span>
        ))}
      </div>
    </div>
  )
}
