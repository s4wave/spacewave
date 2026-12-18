// ChipTone is the meaning a chip's color carries: a neutral label, work in
// progress or a highlighted tag (info), or the success, warning and error of
// a status. Info is blue rather than the brand, because the brand is red and
// would read as an error. The classes are literal so Tailwind emits them.
export type ChipTone = 'neutral' | 'info' | 'success' | 'warning' | 'error'

// toneDot colors a status dot, such as a filter chip's.
export const toneDot: Record<ChipTone, string> = {
  neutral: 'bg-foreground-alt/60',
  info: 'bg-blue-400',
  success: 'bg-success',
  warning: 'bg-warning',
  error: 'bg-error',
}

// toneChip colors a chip's border, fill and text, such as a status or tag.
export const toneChip: Record<ChipTone, string> = {
  neutral: 'border-foreground/12 bg-foreground/5 text-foreground-alt',
  info: 'border-blue-400/30 bg-blue-400/10 text-blue-400',
  success: 'border-success/30 bg-success/10 text-success',
  warning: 'border-warning/30 bg-warning/10 text-warning',
  error: 'border-error/30 bg-error/10 text-error',
}
