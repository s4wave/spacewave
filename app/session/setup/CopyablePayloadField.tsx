import { CopyButton } from '@s4wave/web/ui/CopyButton.js'

export interface CopyablePayloadFieldProps {
  value: string
  label: string
}

// CopyablePayloadField shows a pairing payload in a one-line field that selects
// whole, with a button inside its edge that copies it.
export function CopyablePayloadField({
  value,
  label,
}: CopyablePayloadFieldProps) {
  return (
    <div className="border-foreground/20 bg-background/20 focus-within:border-brand/50 flex h-9 w-full min-w-0 items-center gap-1 rounded-md border pr-1 pl-3 transition-colors pointer-coarse:h-11">
      <input
        readOnly
        value={value}
        aria-label={label}
        className="text-foreground h-full min-w-0 flex-1 truncate bg-transparent font-mono text-xs select-all focus:outline-none"
        onClick={(e) => e.currentTarget.select()}
      />
      <CopyButton
        text={value}
        label={`Copy ${label.toLowerCase()}`}
        size="md"
        variant="toolbar"
      />
    </div>
  )
}
