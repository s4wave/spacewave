import type { ReactNode, Ref } from 'react'
import { LuX } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from '@s4wave/web/ui/tooltip.js'

// BreadcrumbInspectorShellProps are the props of BreadcrumbInspectorShell.
export interface BreadcrumbInspectorShellProps {
  // icon is the scope's leading icon, drawn at size-4.
  icon: ReactNode
  // title names what the overlay inspects.
  title: ReactNode
  // scope is the subtle suffix after the title, such as Object, Space or
  // Account. A compact shell leaves it out.
  scope?: ReactNode
  // subtitle is one muted line under the title.
  subtitle?: ReactNode
  // titleAddon follows the title, such as a badge; it can reveal itself on
  // header hover through the group/header variant.
  titleAddon?: ReactNode
  // tabs is the lens tab strip between the title and the actions.
  tabs?: ReactNode
  // actions sit before Close.
  actions?: ReactNode
  // onClose adds the Close button; leave it out where the overlay cannot
  // close.
  onClose?: () => void
  // compact tightens the bar and body for a narrow container.
  compact?: boolean
  // containerRef receives the shell's root element, such as for density.
  containerRef?: Ref<HTMLDivElement>
  // bodyClassName styles the centered column.
  bodyClassName?: string
  children: ReactNode
}

// InspectorTitleProps are the props of InspectorTitle.
interface InspectorTitleProps {
  icon: ReactNode
  title: ReactNode
  scope?: ReactNode
  subtitle?: ReactNode
  titleAddon?: ReactNode
  // beside is set when lens tabs share the bar with the title.
  beside: boolean
  compact: boolean
}

// InspectorTitle is the shell's leading title block. Beside lens tabs it
// yields to them below the 2xl container width: the tabs carry the overlay's
// navigation, and the bottom bar breadcrumb already names what is inspected.
// The title stays in the accessibility tree as the overlay's h1, and the
// block clips so no piece of it paints over the tabs.
function InspectorTitle({
  icon,
  title,
  scope,
  subtitle,
  titleAddon,
  beside,
  compact,
}: InspectorTitleProps) {
  return (
    <div
      className={cn(
        'text-foreground group/header flex min-w-0 flex-1 items-center gap-2 overflow-hidden font-semibold select-none',
        compact ? 'text-xs' : 'text-sm',
        beside && 'sr-only @2xl:not-sr-only @2xl:flex',
      )}
    >
      <span
        aria-hidden
        className={cn(
          'flex shrink-0',
          compact ? '[&>svg]:size-3.5' : '[&>svg]:size-4',
        )}
      >
        {icon}
      </span>
      <div className="min-w-0">
        {/* The title is the overlay's h1: the frame hides the page beneath,
            so the lens sections' h2s nest under it. */}
        <div className="flex min-w-0 items-baseline gap-1.5">
          <h1 className="min-w-0 truncate tracking-tight">{title}</h1>
          {/* The scope yields to the title below the md container width,
              or the 4xl width beside lens tabs, since the title names what
              is inspected. */}
          {scope ? (
            <span
              className={cn(
                'text-foreground-alt/60 hidden shrink-0 truncate font-normal',
                beside ? '@4xl:inline' : '@md:inline',
              )}
            >
              · {scope}
            </span>
          ) : null}
        </div>
        {subtitle ? (
          <span className="text-foreground-alt/60 block truncate text-xs leading-tight font-normal">
            {subtitle}
          </span>
        ) : null}
      </div>
      {titleAddon}
    </div>
  )
}

/**
 * BreadcrumbInspectorShell is the overlay a bottom-bar breadcrumb opens for
 * the Account, a Space or an Object: one h-9 top bar with the scope icon,
 * the title and its scope suffix, an optional lens tab strip, the actions and
 * Close, over a scrolling body that centers one max-w-2xl column of plain
 * divided cards. It uses the dashboard's surface tokens only.
 */
export function BreadcrumbInspectorShell({
  icon,
  title,
  scope,
  subtitle,
  titleAddon,
  tabs,
  actions,
  onClose,
  compact = false,
  containerRef,
  bodyClassName,
  children,
}: BreadcrumbInspectorShellProps) {
  return (
    <div
      ref={containerRef}
      className="bg-background-primary @container relative flex h-full w-full flex-col overflow-hidden"
    >
      <header
        className={cn(
          'border-foreground/8 flex shrink-0 items-center justify-between border-b',
          compact ? 'min-h-8 gap-1.5 px-2.5 py-1' : 'min-h-9 gap-3 px-4',
          subtitle && !compact && 'py-1.5',
        )}
      >
        <InspectorTitle
          icon={icon}
          title={title}
          scope={compact ? undefined : scope}
          subtitle={subtitle}
          titleAddon={titleAddon}
          beside={!!tabs}
          compact={compact}
        />
        {tabs ? <div className="flex min-w-0 shrink-0">{tabs}</div> : null}
        {actions || onClose ? (
          <div className="flex shrink-0 flex-wrap items-center justify-end gap-1.5">
            {actions}
            {onClose ? (
              <Tooltip>
                <TooltipTrigger asChild>
                  <DashboardButton
                    icon={<LuX aria-hidden className="size-4" />}
                    aria-label="Close"
                    onClick={onClose}
                  />
                </TooltipTrigger>
                <TooltipContent side="bottom">Close</TooltipContent>
              </Tooltip>
            ) : null}
          </div>
        ) : null}
      </header>

      <div
        className={cn(
          'min-h-0 flex-1 overflow-auto',
          compact ? 'px-2.5 py-2' : 'px-4 py-3',
        )}
      >
        <div className={cn('mx-auto w-full max-w-2xl', bodyClassName)}>
          {children}
        </div>
      </div>
    </div>
  )
}
