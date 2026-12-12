export type BadgeVariant =
  | 'default'
  | 'secondary'
  | 'destructive'
  | 'outline'
  | 'subtle'
  | 'conflict'
  | 'brand'
  | 'success'
  | 'muted'
  | 'release'

export interface BadgeVariantOptions {
  variant?: BadgeVariant | null
  className?: string
}

export function badgeVariants({
  variant = 'default',
  className,
}: BadgeVariantOptions = {}): string {
  const v = variant ?? 'default'
  const base = `sw-badge sw-badge--${v}`
  return className ? `${base} ${className}` : base
}
