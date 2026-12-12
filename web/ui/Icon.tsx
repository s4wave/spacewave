import type { ComponentType } from 'react'
import {
  LuArrowLeft,
  LuArrowRight,
  LuCalendar,
  LuCheck,
  LuChevronDown,
  LuChevronRight,
  LuCircleAlert,
  LuClock,
  LuCopy,
  LuExternalLink,
  LuFile,
  LuFilter,
  LuFolder,
  LuHeart,
  LuHouse,
  LuInfo,
  LuLink,
  LuList,
  LuLock,
  LuMail,
  LuMenu,
  LuMessageSquare,
  LuPalette,
  LuPencil,
  LuPlus,
  LuRefreshCw,
  LuSearch,
  LuSettings,
  LuShare2,
  LuSparkles,
  LuStar,
  LuTag,
  LuTrash2,
  LuUser,
  LuUsers,
  LuX,
} from 'react-icons/lu'

import { cn } from '../style/utils.js'

const iconMap = {
  alert: LuCircleAlert,
  'arrow-left': LuArrowLeft,
  'arrow-right': LuArrowRight,
  calendar: LuCalendar,
  check: LuCheck,
  'chevron-down': LuChevronDown,
  'chevron-right': LuChevronRight,
  clock: LuClock,
  copy: LuCopy,
  edit: LuPencil,
  'external-link': LuExternalLink,
  file: LuFile,
  filter: LuFilter,
  folder: LuFolder,
  heart: LuHeart,
  home: LuHouse,
  info: LuInfo,
  link: LuLink,
  list: LuList,
  lock: LuLock,
  mail: LuMail,
  menu: LuMenu,
  message: LuMessageSquare,
  palette: LuPalette,
  plus: LuPlus,
  refresh: LuRefreshCw,
  search: LuSearch,
  settings: LuSettings,
  share: LuShare2,
  sparkles: LuSparkles,
  star: LuStar,
  tag: LuTag,
  trash: LuTrash2,
  user: LuUser,
  users: LuUsers,
  x: LuX,
} satisfies Record<string, ComponentType<{ className?: string }>>

/** IconName enumerates the typed icon names carried by the Spacewave host. */
export type IconName = keyof typeof iconMap

/** ICON_NAMES lists every supported IconName in sorted order. */
export const ICON_NAMES = Object.keys(iconMap) as readonly IconName[]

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
