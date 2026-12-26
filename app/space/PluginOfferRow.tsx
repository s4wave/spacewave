import type { ComponentType } from 'react'
import { LuPlus } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import { Spinner } from '@s4wave/web/ui/loading/Spinner.js'

interface PluginOfferRowProps {
  name: string
  description: string
  // revision is the stored build revision, empty when the catalog has none.
  revision: string
  icon: ComponentType<{ className?: string }>
  // permissionSummary describes what the plugin can access, shown beside +.
  permissionSummary?: string
  // adding is true while this plugin's add is in flight.
  adding: boolean
  disabled: boolean
  onAdd: () => void
}

// PluginOfferRow is one plugin a Space can add, as a full-width row of a
// settings card: the plugin's icon, its name and revision over one line of
// description. Pressing the row adds the plugin.
export function PluginOfferRow({
  name,
  description,
  revision,
  icon: Icon,
  permissionSummary = 'Space access',
  adding,
  disabled,
  onAdd,
}: PluginOfferRowProps) {
  return (
    <button
      type="button"
      onClick={onAdd}
      disabled={disabled}
      className={cn(
        'flex w-full items-center gap-3 px-3.5 py-2 text-left transition-colors',
        'focus-visible:outline-brand focus-visible:outline-2 focus-visible:-outline-offset-2',
        'enabled:hover:bg-foreground/4',
        disabled && 'cursor-not-allowed opacity-60',
      )}
    >
      <span className="bg-brand/10 flex size-8 shrink-0 items-center justify-center rounded-md">
        {adding ? (
          <Spinner variant="brand" />
        ) : (
          <Icon className="text-brand size-4" />
        )}
      </span>
      <span className="flex min-w-0 flex-1 flex-col">
        <span className="flex items-baseline gap-1.5">
          <span className="text-foreground truncate text-xs font-medium">
            {name}
          </span>
          {revision && (
            <span className="text-foreground-alt/60 shrink-0 text-xs tabular-nums">
              rev {revision}
            </span>
          )}
        </span>
        <span className="text-foreground-alt/60 truncate text-xs">
          {description}
        </span>
      </span>
      <span className="text-foreground-alt/70 text-metadata flex shrink-0 items-center gap-1.5">
        <span>{permissionSummary}</span>
        <LuPlus aria-hidden className="size-3.5 shrink-0" />
      </span>
    </button>
  )
}
