import { useId, useMemo, useState, type ReactNode } from 'react'
import { LuCheck, LuChevronsUpDown, LuFolder, LuSearch } from 'react-icons/lu'

import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@s4wave/web/ui/Popover.js'
import {
  filterSourceKeys,
  partitionPluginSources,
} from './space-plugin-sources.js'

const MAX_VISIBLE_FOLDERS = 100

export interface SpacePluginSourcePickerProps {
  label: string
  value: string
  sources: readonly string[]
  placeholder: string
  disabled: boolean
  onChange: (value: string) => void
  children?: ReactNode
}

/**
 * SpacePluginSourcePicker lets a person search and pick a Space source folder.
 * Internal system namespaces (such as glados caches and git-lfs) stay hidden
 * unless explicitly toggled on.
 */
export function SpacePluginSourcePicker({
  label,
  value,
  sources,
  placeholder,
  disabled,
  onChange,
  children,
}: SpacePluginSourcePickerProps) {
  const id = useId()
  const listId = useId()
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const [showSystem, setShowSystem] = useState(false)

  const { folders, systemFolders } = useMemo(
    () => partitionPluginSources(sources),
    [sources],
  )
  const activePool = useMemo(
    () => (showSystem ? [...folders, ...systemFolders] : folders),
    [folders, systemFolders, showSystem],
  )
  const { items, hiddenCount } = useMemo(
    () => filterSourceKeys(activePool, query, MAX_VISIBLE_FOLDERS),
    [activePool, query],
  )
  const hiddenSystemMatches = useMemo(() => {
    if (showSystem || systemFolders.length === 0) return 0
    if (query.trim() === '') return systemFolders.length
    const needle = query.trim().toLowerCase()
    return systemFolders.filter((key) => key.toLowerCase().includes(needle))
      .length
  }, [showSystem, systemFolders, query])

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
              {value || placeholder}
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
              aria-label="Filter source folders"
              value={query}
              onChange={(event) => setQuery(event.target.value)}
              placeholder="Filter folders…"
              className="placeholder:text-foreground-alt/70 text-foreground w-full bg-transparent text-xs outline-none"
            />
          </div>
          <div
            id={listId}
            role="listbox"
            aria-label={label}
            className="max-h-60 overflow-y-auto py-1"
          >
            {items.map((folderKey) => {
              const selected = folderKey === value
              return (
                <button
                  key={folderKey}
                  type="button"
                  role="option"
                  aria-selected={selected}
                  onClick={() => handleSelect(folderKey)}
                  className="hover:bg-foreground/6 text-foreground flex min-h-8 w-full items-center gap-2 px-2.5 py-1.5 text-left text-xs [@media(pointer:coarse)]:min-h-11"
                >
                  <LuFolder
                    aria-hidden="true"
                    className="text-foreground-alt size-3.5 shrink-0"
                  />
                  <span className="flex-1 truncate">{folderKey}</span>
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
                  ? 'No matching folders.'
                  : 'No source folders in this Space yet.'}
              </div>
            )}
            {hiddenCount > 0 && (
              <div className="text-foreground-alt px-3 py-1.5 text-xs">
                Type to filter {hiddenCount} more folders
              </div>
            )}
          </div>
          {systemFolders.length > 0 && (
            <div className="border-foreground/8 flex items-center justify-between border-t px-2.5 py-1.5">
              <button
                type="button"
                onClick={() => setShowSystem((prev) => !prev)}
                className="text-foreground-alt hover:text-foreground min-h-6 text-xs"
              >
                {showSystem
                  ? 'Hide system folders'
                  : `Show ${hiddenSystemMatches} system ${hiddenSystemMatches === 1 ? 'folder' : 'folders'}`}
              </button>
            </div>
          )}
        </PopoverContent>
      </Popover>
      {children}
    </div>
  )
}
