import type { ReactNode } from 'react'

import { cn } from '../style/utils.js'

/** StackDirection selects vertical column or horizontal row flow. */
export type StackDirection = 'vertical' | 'horizontal'

/** StackGap selects a spacing token between child elements. */
export type StackGap = 'none' | 'xs' | 'sm' | 'md' | 'lg'

/** StackAlign selects cross-axis alignment. */
export type StackAlign = 'start' | 'center' | 'end' | 'stretch'

/** StackJustify selects main-axis distribution. */
export type StackJustify = 'start' | 'center' | 'end' | 'between'

/** StackProps configures a flex stack container without writing utility classes. */
export interface StackProps {
  direction?: StackDirection
  gap?: StackGap
  align?: StackAlign
  justify?: StackJustify
  wrap?: boolean
  className?: string
  children: ReactNode
}

const gapClasses: Record<StackGap, string> = {
  none: 'gap-0',
  xs: 'gap-1',
  sm: 'gap-2',
  md: 'gap-3',
  lg: 'gap-4',
}

const alignClasses: Record<StackAlign, string> = {
  start: 'items-start',
  center: 'items-center',
  end: 'items-end',
  stretch: 'items-stretch',
}

const justifyClasses: Record<StackJustify, string> = {
  start: 'justify-start',
  center: 'justify-center',
  end: 'justify-end',
  between: 'justify-between',
}

/** Stack arranges children vertically or horizontally using Spacewave spacing tokens. */
export function Stack({
  direction = 'vertical',
  gap = 'sm',
  align = 'stretch',
  justify = 'start',
  wrap = false,
  className,
  children,
}: StackProps) {
  return (
    <div
      data-slot="stack"
      data-direction={direction}
      className={cn(
        'flex',
        direction === 'horizontal' ? 'flex-row' : 'flex-col',
        gapClasses[gap],
        alignClasses[align],
        justifyClasses[justify],
        wrap && 'flex-wrap',
        className,
      )}
    >
      {children}
    </div>
  )
}
