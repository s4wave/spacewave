import type { ReactNode } from 'react'

// RowQuestion opens under a settings row whose press needs a second one: what
// will happen, and the press that does it, in the column of the row's own
// press. The row's press reads Cancel while the question is open, so focus
// stays where it was.
export function RowQuestion({
  action,
  children,
}: {
  action: ReactNode
  children: ReactNode
}) {
  return (
    <div className="mt-2 flex items-center justify-between gap-3">
      <p
        role="status"
        className="text-foreground-alt min-w-0 flex-1 text-xs leading-relaxed text-pretty"
      >
        {children}
      </p>
      {action}
    </div>
  )
}
