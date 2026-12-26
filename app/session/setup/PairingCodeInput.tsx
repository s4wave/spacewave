import { useCallback, type ClipboardEvent, type KeyboardEvent } from 'react'

import { cn } from '@s4wave/web/style/utils.js'

import { cleanPairingCode, formatPairingCode } from './pairing-code.js'

export interface PairingCodeInputProps {
  value: string
  onChange: (value: string) => void
  onSubmit: () => void
  disabled?: boolean
}

// PairingCodeInput is the focused field for an 8-character pairing code. It
// draws the code as PairingCodeChip shows it on the other device, accepts a
// pasted code in any grouping, and submits on Enter.
export function PairingCodeInput({
  value,
  onChange,
  onSubmit,
  disabled,
}: PairingCodeInputProps) {
  const handlePaste = (e: ClipboardEvent) => {
    e.preventDefault()
    onChange(cleanPairingCode(e.clipboardData.getData('text')))
  }
  const handleKeyDown = (e: KeyboardEvent) => {
    if (e.key === 'Enter') onSubmit()
  }
  const focusInput = useCallback((node: HTMLInputElement | null) => {
    node?.focus()
  }, [])

  return (
    <input
      ref={focusInput}
      type="text"
      autoComplete="off"
      autoCapitalize="characters"
      spellCheck={false}
      value={formatPairingCode(value)}
      onChange={(e) => onChange(cleanPairingCode(e.target.value))}
      onPaste={handlePaste}
      onKeyDown={handleKeyDown}
      aria-label="Pairing code"
      placeholder="XXXX XXXX"
      maxLength={9}
      disabled={disabled}
      className={cn(
        'border-foreground/20 bg-background/20 text-foreground mx-auto block h-14 w-56 max-w-full rounded-md border px-3 text-center font-mono text-2xl font-bold tracking-brand-wide transition-colors',
        'placeholder:text-foreground/40 focus:border-brand/50 focus:ring-brand/15 focus:ring-2 focus:outline-none',
        'disabled:cursor-not-allowed disabled:opacity-50',
      )}
    />
  )
}
