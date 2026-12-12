export type ButtonVariant =
  | 'default'
  | 'destructive'
  | 'outline'
  | 'secondary'
  | 'ghost'
  | 'link'
  | 'brandOutline'
  | 'quiet'
  | 'destructiveOutline'
  | 'dangerGhost'
  | 'brandGhost'
  | 'muted'
  | 'brandSoft'
  | 'selectedBrand'
  | 'capture'
  | 'unselectedRow'
  | 'selectedRow'
  | 'debugOutline'
  | 'debugGhost'
  | 'destructiveSubtle'
  | 'errorGhost'
  | 'selectedFinder'
  | 'unselectedFinder'
  | 'category'

export type ButtonSize =
  | 'default'
  | 'sm'
  | 'lg'
  | 'icon'
  | 'xs'
  | 'toolbar'
  | 'toolbarSm'
  | 'toolbarWide'
  | 'brandWide'
  | 'toolbarText'
  | 'compact8'
  | 'iconSm'
  | 'iconXs'
  | 'row'
  | 'finderRow'
  | 'commandRow'
  | 'category'

export interface ButtonVariantOptions {
  variant?: ButtonVariant | null
  size?: ButtonSize | null
  className?: string
}

/**
 * buttonVariants returns semantic @layer components classes for callers that
 * style non-Button elements with Button appearance.
 */
export function buttonVariants({
  variant = 'default',
  size = 'default',
  className,
}: ButtonVariantOptions = {}): string {
  const v = variant ?? 'default'
  const s = size ?? 'default'
  const base = `sw-button sw-button--${v} sw-button--size-${s}`
  return className ? `${base} ${className}` : base
}
