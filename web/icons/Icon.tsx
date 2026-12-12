import { cn } from '../style/utils.js'
import { iconMap, type IconName } from './icon-names.js'

/** IconSize selects a standard icon dimension. */
export type IconSize = 'xs' | 'sm' | 'md' | 'lg'

const sizeClasses: Record<IconSize, string> = {
  xs: 'size-3',
  sm: 'size-4',
  md: 'size-5',
  lg: 'size-6',
}

/** IconProps selects a typed icon by name and size. */
export interface IconProps {
  name: IconName
  size?: IconSize
  label?: string
  className?: string
}

/** Icon renders one host-carried icon by typed name; unknown names fail typecheck. */
export function Icon({ name, size = 'sm', label, className }: IconProps) {
  const Glyph = iconMap[name]
  return (
    <span
      data-slot="icon"
      data-icon={name}
      role={label ? 'img' : undefined}
      aria-label={label}
      aria-hidden={label ? undefined : true}
      className={cn(
        'inline-flex shrink-0 items-center justify-center',
        className,
      )}
    >
      <Glyph className={sizeClasses[size]} />
    </span>
  )
}
