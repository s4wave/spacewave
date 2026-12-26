import { cn } from '@s4wave/web/style/utils.js'

// fieldClass draws a one-line input or select at the height of a page size
// CardButton, so a field and its button share one row and one box.
export const fieldClass = cn(
  'border-foreground/20 bg-background/30 text-foreground placeholder:text-foreground-alt/60 h-9 w-full min-w-0 rounded-md border px-3 text-sm transition-colors duration-150 outline-none pointer-coarse:h-11',
  'focus-visible:border-brand/50 focus-visible:ring-brand/20 focus-visible:ring-2',
  'aria-invalid:border-destructive/60 disabled:opacity-50',
)

// fieldLabelClass draws the label above a field.
export const fieldLabelClass =
  'text-foreground-alt mb-1.5 block text-xs font-medium select-none'
