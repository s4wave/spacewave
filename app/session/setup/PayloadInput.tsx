import { cn } from '@s4wave/web/style/utils.js'

export interface PayloadInputProps {
  value: string
  onChange: (value: string) => void
  // label names a field with no label element; id ties it to one.
  label?: string
  id?: string
  placeholder: string
}

// PayloadInput is the field a direct pairing payload is pasted into.
export function PayloadInput({
  value,
  onChange,
  label,
  id,
  placeholder,
}: PayloadInputProps) {
  return (
    <textarea
      id={id}
      value={value}
      onChange={(e) => onChange(e.target.value)}
      aria-label={label}
      placeholder={placeholder}
      rows={3}
      spellCheck={false}
      className={cn(
        'border-foreground/20 bg-background/20 text-foreground block w-full resize-none rounded-md border px-3 py-2 font-mono text-xs break-all transition-colors',
        'placeholder:text-foreground-alt/70 focus:border-brand/50 focus:ring-brand/15 focus:ring-2 focus:outline-none',
      )}
    />
  )
}
