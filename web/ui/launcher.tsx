import {
  useId,
  type ComponentProps,
  type ComponentType,
  type ReactNode,
} from 'react'

import { cn } from '@s4wave/web/style/utils.js'

// LauncherPanel is the raised panel of the landing launcher: a prompt line
// over grouped rows. The prompt is the page's h1, so a page holds one panel.
export function LauncherPanel(props: {
  prompt: ReactNode
  children: ReactNode
  className?: string
}) {
  return (
    <section
      className={cn(
        'border-foreground/11 bg-background-get-started rounded-landing-launcher shadow-landing-launcher border',
        props.className,
      )}
    >
      <h1 className="border-foreground/7 text-foreground/70 text-landing-prompt border-b px-4.5 py-3.25 font-normal">
        {props.prompt}
      </h1>
      <div className="pb-2.5">{props.children}</div>
    </section>
  )
}

// LauncherGroup is a headed group of rows in a LauncherPanel.
export function LauncherGroup(props: { heading: string; children: ReactNode }) {
  const id = useId()
  return (
    <div role="group" aria-labelledby={id}>
      <h2
        id={id}
        className="text-foreground/60 px-5 pt-2.5 pb-1 text-xs font-medium tracking-wide"
      >
        {props.heading}
      </h2>
      {props.children}
    </div>
  )
}

// LauncherIcon is an icon component a launcher tile draws.
export type LauncherIcon = ComponentType<{ className?: string }>

// LauncherTile is the icon tile that leads a launcher row. It is decorative,
// so the row's text names it.
export function LauncherTile(props: {
  icon: LauncherIcon
  warning?: boolean
  className?: string
}) {
  const Icon = props.icon
  return (
    <div
      aria-hidden
      className={cn(
        'bg-foreground/10 rounded-landing-control shadow-landing-tile flex size-9 shrink-0 items-center justify-center',
        props.warning ? 'text-warning' : 'text-foreground',
        props.className,
      )}
    >
      <Icon className="icon-stroke-thin size-5" />
    </div>
  )
}

// launcherRowClass lays out a launcher row: tile, text, then any trailing
// controls. A row holding a LauncherRowButton highlights on hover and shows
// the button's keyboard focus on the whole row.
export const launcherRowClass =
  'text-foreground-alt relative mx-2 flex items-center gap-3 rounded-lg px-3 py-1.5 transition-colors duration-200 has-[[data-row-select]:enabled]:hover:bg-foreground/5 has-[[data-row-select]:focus-visible]:bg-foreground/5 has-[[data-row-select]:focus-visible]:ring-2 has-[[data-row-select]:focus-visible]:ring-ring/50 has-[[data-row-select]:disabled]:opacity-50'

// LauncherRow renders one row: the tile, the row's content, and trailing
// controls, which sit above a LauncherRowButton's full-row hit area. active
// fills the row while it holds an open editor.
export function LauncherRow({
  icon,
  warning,
  active,
  trailing,
  className,
  children,
  ...props
}: ComponentProps<'div'> & {
  icon: LauncherIcon
  warning?: boolean
  active?: boolean
  trailing?: ReactNode
}) {
  return (
    <div
      className={cn(launcherRowClass, active && 'bg-foreground/5', className)}
      {...props}
    >
      <LauncherTile icon={icon} warning={warning} />
      <div className="min-w-0 flex-1">{children}</div>
      {trailing && (
        <div className="relative flex shrink-0 items-center gap-1">
          {trailing}
        </div>
      )}
    </div>
  )
}

// LauncherRowText is a row's title over its detail line, each truncated.
export function LauncherRowText(props: {
  title: ReactNode
  detail?: ReactNode
  warning?: boolean
}) {
  return (
    <>
      <span className="block truncate text-sm font-medium">{props.title}</span>
      {props.detail && (
        <span
          className={cn(
            'block truncate text-xs',
            props.warning ? 'text-warning' : 'opacity-70',
          )}
        >
          {props.detail}
        </span>
      )}
    </>
  )
}

// LauncherRowButton is a row's primary action. Its ::after covers the row, so
// a click anywhere outside the trailing controls activates it.
export function LauncherRowButton({
  className,
  type = 'button',
  ...props
}: ComponentProps<'button'>) {
  return (
    <button
      type={type}
      data-row-select
      className={cn(
        'block w-full min-w-0 cursor-pointer text-left outline-none after:absolute after:inset-0 after:rounded-lg disabled:cursor-default',
        className,
      )}
      {...props}
    />
  )
}
