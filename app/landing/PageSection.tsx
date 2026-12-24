import type { ReactNode } from 'react'

import { cn } from '@s4wave/web/style/utils.js'

// PageSectionHeadingProps configures a PageSectionHeading.
interface PageSectionHeadingProps {
  children: ReactNode
  // lead is one supporting line under the title.
  lead?: ReactNode
  className?: string
}

// PageSectionHeading titles one section of a landing or information page, a
// step below the page title and a step above the cards and rows it heads.
export function PageSectionHeading({
  children,
  lead,
  className,
}: PageSectionHeadingProps) {
  return (
    <div className={cn('mb-8 text-center @lg:mb-10', className)}>
      <h2 className="text-foreground text-2xl leading-tight font-semibold tracking-tight text-balance @lg:text-3xl">
        {children}
      </h2>
      {lead && (
        <p className="text-foreground-alt mx-auto mt-3 max-w-xl text-sm leading-relaxed text-balance @lg:text-base">
          {lead}
        </p>
      )}
    </div>
  )
}
