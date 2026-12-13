import { useId, useMemo, useState } from 'react'
import { LuCheck, LuChevronsUpDown, LuMonitor, LuSearch } from 'react-icons/lu'

import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@s4wave/web/ui/Popover.js'
import {
  filterBuildDevices,
  partitionBuildDevices,
  type BuildDeviceChoice,
} from './space-plugin-devices.js'

const MAX_VISIBLE_DEVICES = 100

export interface SpacePluginDevicePickerProps {
  label: string
  value: string
  devices: readonly BuildDeviceChoice[]
  placeholder: string
  disabled: boolean
  onChange: (value: string) => void
}

/**
 * SpacePluginDevicePicker lets a person search and pick a build device by its
 * label or key. Devices without a selectable forge-worker capability stay
 * hidden unless toggled on.
 */
export function SpacePluginDevicePicker({
  label,
  value,
  devices,
  placeholder,
  disabled,
  onChange,
}: SpacePluginDevicePickerProps) {
  const id = useId()
  const listId = useId()
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const [showOther, setShowOther] = useState(false)

  const { ready, other } = useMemo(
    () => partitionBuildDevices(devices),
    [devices],
  )
  const activePool = useMemo(
    () => (showOther ? [...ready, ...other] : ready),
    [ready, other, showOther],
  )
  const { items, hiddenCount } = useMemo(
    () => filterBuildDevices(activePool, query, MAX_VISIBLE_DEVICES),
    [activePool, query],
  )
  const hiddenOtherMatches = useMemo(() => {
    if (showOther || other.length === 0) return 0
    if (query.trim() === '') return other.length
    const needle = query.trim().toLowerCase()
    return other.filter(
      (device) =>
        device.label.toLowerCase().includes(needle) ||
        device.key.toLowerCase().includes(needle),
    ).length
  }, [showOther, other, query])

  const selectedDevice = useMemo(
    () => devices.find((device) => device.key === value),
    [devices, value],
  )
  const displayLabel = selectedDevice?.label || value || placeholder

  const handleOpenChange = (next: boolean) => {
    setOpen(next)
    if (!next) {
      setQuery('')
    }
  }

  const handleSelect = (nextKey: string) => {
    onChange(nextKey)
    setOpen(false)
    setQuery('')
  }

  return (
    <div className="space-y-1">
      <label htmlFor={id} className="text-xs">
        {label}
      </label>
      <Popover open={open} onOpenChange={handleOpenChange}>
        <PopoverTrigger asChild>
          <button
            id={id}
            type="button"
            role="combobox"
            aria-expanded={open}
            aria-controls={listId}
            disabled={disabled}
            className="border-foreground/10 bg-background text-foreground flex min-h-8 w-full items-center justify-between gap-2 rounded-md border px-2.5 py-1.5 text-left text-xs disabled:opacity-50 [@media(pointer:coarse)]:min-h-11"
          >
            <span
              className={value ? 'truncate' : 'text-foreground-alt truncate'}
            >
              {displayLabel}
            </span>
            <LuChevronsUpDown
              aria-hidden="true"
              className="text-foreground-alt size-3.5 shrink-0"
            />
          </button>
        </PopoverTrigger>
        <PopoverContent align="start" variant="status">
          <div className="border-foreground/8 flex items-center gap-2 border-b px-2.5 py-2">
            <LuSearch
              aria-hidden="true"
              className="text-foreground-alt size-3.5 shrink-0"
            />
            <input
              type="text"
              aria-label="Filter build devices"
              value={query}
              onChange={(event) => setQuery(event.target.value)}
              placeholder="Filter devices…"
              className="placeholder:text-foreground-alt/70 text-foreground w-full bg-transparent text-xs outline-none"
            />
          </div>
          <div
            id={listId}
            role="listbox"
            aria-label={label}
            className="max-h-60 overflow-y-auto py-1"
          >
            {items.map((device) => {
              const selected = device.key === value
              const showSubkey = device.label !== device.key
              return (
                <button
                  key={device.key}
                  type="button"
                  role="option"
                  aria-selected={selected}
                  onClick={() => handleSelect(device.key)}
                  className="hover:bg-foreground/6 text-foreground flex min-h-8 w-full items-center gap-2 px-2.5 py-1.5 text-left text-xs [@media(pointer:coarse)]:min-h-11"
                >
                  <LuMonitor
                    aria-hidden="true"
                    className="text-foreground-alt size-3.5 shrink-0"
                  />
                  <span className="min-w-0 flex-1">
                    <span className="block truncate">{device.label}</span>
                    {showSubkey && (
                      <span className="text-foreground-alt block truncate text-xs">
                        {device.key}
                      </span>
                    )}
                  </span>
                  {selected && (
                    <LuCheck
                      aria-hidden="true"
                      className="text-foreground size-3.5 shrink-0"
                    />
                  )}
                </button>
              )
            })}
            {items.length === 0 && (
              <div className="text-foreground-alt px-3 py-4 text-center text-xs">
                {query.trim()
                  ? 'No matching devices.'
                  : 'No build devices ready in this Space.'}
              </div>
            )}
            {hiddenCount > 0 && (
              <div className="text-foreground-alt px-3 py-1.5 text-xs">
                Type to filter {hiddenCount} more devices
              </div>
            )}
          </div>
          {other.length > 0 && (
            <div className="border-foreground/8 flex items-center justify-between border-t px-2.5 py-1.5">
              <button
                type="button"
                onClick={() => setShowOther((prev) => !prev)}
                className="text-foreground-alt hover:text-foreground min-h-6 text-xs"
              >
                {showOther
                  ? 'Hide other devices'
                  : `Show ${hiddenOtherMatches} other ${hiddenOtherMatches === 1 ? 'device' : 'devices'}`}
              </button>
            </div>
          )}
        </PopoverContent>
      </Popover>
    </div>
  )
}
