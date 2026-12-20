import { use, useId } from 'react'

import { cn } from '@s4wave/web/style/utils.js'

import { hostRetry } from './os-host.js'
import { OSHostContext } from './os-host-context.js'
import { OSHostStatusLine } from './OSHostStatusLine.js'
import { fieldClass, pressClass } from './setup-styles.js'

/**
 * OSHostPicker chooses the Device that hosts the open OS Config and states
 * its link under the editor's bar. It reads OSHostContext and draws nothing
 * without it. A Device that cannot host shows but cannot be chosen; the
 * chosen host stays selected while it is gone or unavailable.
 */
export function OSHostPicker() {
  const host = use(OSHostContext)
  const statusId = useId()
  if (!host) return null
  const { status, devices, chosen } = host
  const listed = devices.some((d) => d.key === chosen)
  return (
    <section
      aria-label="OS host"
      className="border-foreground/6 viewer-inset-x flex flex-wrap items-baseline gap-x-3 gap-y-1 border-b py-2 text-xs"
    >
      {devices.length > 0 && (
        <label className="flex min-w-0 items-center gap-2">
          <span className="text-foreground-alt shrink-0">OS host</span>
          <select
            value={chosen}
            onChange={(e) => host.choose(e.target.value)}
            aria-describedby={statusId}
            className={cn(fieldClass, 'max-w-64 min-w-0')}
          >
            {!listed && (
              <option value={chosen} disabled>
                {chosen ? `${chosen} (removed)` : 'Choose a host'}
              </option>
            )}
            {devices.map((d) => (
              <option
                key={d.key}
                value={d.key}
                disabled={!!d.problem && d.key !== chosen}
              >
                {d.label}
                {d.local ? ' (this Device)' : ''}
                {d.problem ? ' (unavailable)' : ''}
              </option>
            ))}
          </select>
        </label>
      )}
      {/* Beside the picker while 12rem fits, else on its own row. */}
      <OSHostStatusLine
        id={statusId}
        status={status}
        className="grow basis-48"
      />
      {hostRetry(status) && (
        <button type="button" onClick={host.retry} className={pressClass}>
          Retry
        </button>
      )}
    </section>
  )
}
