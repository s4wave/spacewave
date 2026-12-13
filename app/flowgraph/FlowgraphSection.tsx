import type { ReactNode } from 'react'

// Section is one titled group of inspector facts.
export function Section({
  title,
  children,
}: {
  title: string
  children: ReactNode
}) {
  return (
    <section className="flex flex-col gap-1.5">
      <h3 className="text-muted-foreground font-medium">{title}</h3>
      {children}
    </section>
  )
}
