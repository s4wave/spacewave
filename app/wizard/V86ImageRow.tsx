import type { ReactNode } from 'react'

import { Button } from '@s4wave/web/ui/button.js'

// V86ImageRowProps describes one image a new VM can boot.
export interface V86ImageRowProps {
  icon: ReactNode
  title: string
  detail?: string
  selected: boolean
  onSelect: () => void
}

// V86ImageRow is one image choice in the VM wizard's image list.
export function V86ImageRow({
  icon,
  title,
  detail,
  selected,
  onSelect,
}: V86ImageRowProps) {
  return (
    <Button
      type="button"
      aria-pressed={selected}
      variant={selected ? 'selectedRow' : 'unselectedRow'}
      size="row"
      className="w-full justify-start text-left whitespace-normal"
      onClick={onSelect}
    >
      <span
        aria-hidden
        className="bg-foreground/5 text-foreground-alt flex size-8 shrink-0 items-center justify-center rounded-md"
      >
        {icon}
      </span>
      <span className="flex min-w-0 flex-1 flex-col gap-0.5">
        <span className="text-foreground truncate text-sm font-medium">
          {title}
        </span>
        {detail && (
          <span className="text-foreground-alt text-xs leading-relaxed font-normal">
            {detail}
          </span>
        )}
      </span>
    </Button>
  )
}
