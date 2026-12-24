import { useId, useMemo, useState, type ReactNode } from 'react'
import type { IconType } from 'react-icons'
import { LuCheck, LuChevronsUpDown, LuSearch } from 'react-icons/lu'

import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@s4wave/web/ui/Popover.js'
import { filterPluginChoices, type PluginChoice } from './plugin-choices.js'

const MAX_VISIBLE_CHOICES = 100

// PluginPickerWords names what a picker lists.
export interface PluginPickerWords {
  // filter labels the filter box, such as "Filter build devices".
  filter: string
  // one and many name the choices, such as "device" and "devices".
  one: string
  many: string
  // hidden names the group that stays hidden until toggled on.
  hidden: string
  // empty is the text shown when no choice is offered.
  empty: string
}

export interface SpacePluginPickerProps {
  label: string
  value: string
  // shown and hidden are the choices in display order. The hidden ones stay
  // out of the list until the person toggles them on.
  shown: readonly PluginChoice[]
  hidden: readonly PluginChoice[]
  words: PluginPickerWords
  icon: IconType
  placeholder: string
  disabled: boolean
  onChange: (value: string) => void
  // children render under the control, such as a press for the picked choice.
  children?: ReactNode
}

/** SpacePluginPicker lets a person search a list of World objects and pick one. */
export function SpacePluginPicker({
  label,
  value,
  shown,
  hidden,
  words,
  icon: Icon,
  placeholder,
  disabled,
  onChange,
  children,
}: SpacePluginPickerProps) {
  const id = useId()
  const listId = useId()
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const [showHidden, setShowHidden] = useState(false)

  // Filter the offered choices, and count the hidden ones that match.
  const { items, hiddenCount } = useMemo(
    () =>
      filterPluginChoices(
        showHidden ? [...shown, ...hidden] : shown,
        query,
        MAX_VISIBLE_CHOICES,
      ),
    [shown, hidden, showHidden, query],
  )
  const hiddenMatches = useMemo(
    () => filterPluginChoices(hidden, query, hidden.length).items.length,
    [hidden, query],
  )
  const picked = (choice: PluginChoice) => choice.key === value
  const selectedLabel = (shown.find(picked) ?? hidden.find(picked))?.label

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
              {selectedLabel || value || placeholder}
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
              aria-label={words.filter}
              value={query}
              onChange={(event) => setQuery(event.target.value)}
              placeholder={`Filter ${words.many}…`}
              className="placeholder:text-foreground-alt/70 text-foreground w-full bg-transparent text-xs outline-none"
            />
          </div>
          <div
            id={listId}
            role="listbox"
            aria-label={label}
            className="max-h-60 overflow-y-auto py-1"
          >
            {items.map((choice) => {
              const selected = choice.key === value
              const showSubkey = choice.label !== choice.key
              return (
                <button
                  key={choice.key}
                  type="button"
                  role="option"
                  aria-selected={selected}
                  onClick={() => handleSelect(choice.key)}
                  className="hover:bg-foreground/6 text-foreground flex min-h-8 w-full items-center gap-2 px-2.5 py-1.5 text-left text-xs [@media(pointer:coarse)]:min-h-11"
                >
                  <Icon
                    aria-hidden="true"
                    className="text-foreground-alt size-3.5 shrink-0"
                  />
                  <span className="min-w-0 flex-1">
                    <span className="block truncate">{choice.label}</span>
                    {showSubkey && (
                      <span className="text-foreground-alt block truncate text-xs">
                        {choice.key}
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
                {query.trim() ? `No matching ${words.many}.` : words.empty}
              </div>
            )}
            {hiddenCount > 0 && (
              <div className="text-foreground-alt px-3 py-1.5 text-xs">
                Type to filter {hiddenCount} more {words.many}
              </div>
            )}
          </div>
          {hidden.length > 0 && (
            <div className="border-foreground/8 flex items-center justify-between border-t px-2.5 py-1.5">
              <button
                type="button"
                onClick={() => setShowHidden((prev) => !prev)}
                className="text-foreground-alt hover:text-foreground min-h-6 text-xs"
              >
                {showHidden
                  ? `Hide ${words.hidden} ${words.many}`
                  : `Show ${hiddenMatches} ${words.hidden} ${hiddenMatches === 1 ? words.one : words.many}`}
              </button>
            </div>
          )}
        </PopoverContent>
      </Popover>
      {children}
    </div>
  )
}
