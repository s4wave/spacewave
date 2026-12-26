import { useCallback, useState } from 'react'
import { LuCheck, LuCopy } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'

import { formatPairingCode } from './pairing-code.js'

interface PairingCodeChipProps {
  code: string
  className?: string
}

// PairingCodeChip renders an 8-character pairing code as a centered, copyable
// chip matching the code-entry field. The copy icon turns to a check for a
// short while after a copy.
export function PairingCodeChip({ code, className }: PairingCodeChipProps) {
  const [copied, setCopied] = useState(false)

  const handleCopy = useCallback(() => {
    void navigator.clipboard.writeText(code).then(() => {
      setCopied(true)
      window.setTimeout(() => setCopied(false), 2000)
    })
  }, [code])

  return (
    <>
      <button
        type="button"
        onClick={handleCopy}
        aria-label="Copy pairing code"
        title="Copy"
        className={cn(
          'border-foreground/20 bg-background/20 text-foreground flex h-14 cursor-pointer items-center justify-center gap-3 rounded-md border px-4 font-mono text-2xl font-bold tracking-brand-wide transition-colors',
          'hover:border-foreground/40 hover:bg-foreground/8 active:bg-foreground/5',
          'focus-visible:outline-brand focus-visible:outline-2 focus-visible:outline-offset-2',
          copied && 'border-success/40 hover:border-success/40',
          className,
        )}
      >
        <span className="select-all">{formatPairingCode(code)}</span>
        {copied ? (
          <LuCheck aria-hidden className="text-success size-4 shrink-0" />
        ) : (
          <LuCopy aria-hidden className="text-foreground-alt size-4 shrink-0" />
        )}
      </button>
      <span role="status" className="sr-only">
        {copied ? 'Copied' : ''}
      </span>
    </>
  )
}
