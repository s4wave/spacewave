import type { ReactNode } from 'react'

import { cn } from '../style/utils.js'

/** PageProps configures the pane layout container for a Space app view. */
export interface PageProps {
  title: string
  lead?: string
  className?: string
  children: ReactNode
}

/** Page renders the standard pane container with a title, optional lead line, and stacked content. */
export function Page({ title, lead, className, children }: PageProps) {
  return (
    <section
      data-slot="page"
      className={cn(
        'mx-auto flex w-full max-w-xl flex-col gap-4 p-4',
        className,
      )}
    >
      <header className="flex flex-col gap-1">
        <h2 className="text-foreground text-xl font-semibold tracking-tight">
          {title}
        </h2>
        {lead ? <p className="text-foreground-alt text-sm">{lead}</p> : null}
      </header>
      <div className="flex flex-col gap-2.5">{children}</div>
    </section>
  )
}
