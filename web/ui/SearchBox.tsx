import { useState, useRef, useCallback, type KeyboardEvent } from 'react'
import { LuSearch } from 'react-icons/lu'
import { cn } from '../style/utils.js'
import { Button } from './button.js'

export interface SearchBoxProps {
  label?: string
  value?: string
  onChange?: (value: string) => void
  placeholder?: string
  className?: string
  focusOnMount?: boolean
  onSearch?: (query: string) => void
  onBlur?: () => void
}

// SearchBox renders either a controlled labeled search input or, when
// uncontrolled, a collapsed toolbar icon button that expands on click.
export function SearchBox({
  label,
  value,
  onChange,
  placeholder = 'Search',
  className,
  focusOnMount = false,
  onSearch,
  onBlur,
}: SearchBoxProps) {
  const initialFocusRef = useRef(focusOnMount)
  const [focused, setFocused] = useState(() => initialFocusRef.current)
  const [query, setQuery] = useState('')
  const inputRef = useRef<HTMLInputElement>(null)
  const focusRequestedRef = useRef(initialFocusRef.current)
  const focusInputSoon = useCallback(() => {
    focusRequestedRef.current = true
    queueMicrotask(() => inputRef.current?.focus())
  }, [])
  const setInputRef = useCallback((el: HTMLInputElement | null) => {
    inputRef.current = el
    if (el && focusRequestedRef.current) {
      focusRequestedRef.current = false
      el.focus()
    }
  }, [])

  const handleSearchBlur = useCallback(() => {
    setFocused(false)
    if (query.trim() && onSearch) {
      onSearch(query)
    }
    onBlur?.()
  }, [query, onSearch, onBlur])

  const handleKeyDown = useCallback(
    (e: KeyboardEvent<HTMLInputElement>) => {
      if (e.key === 'Enter' && query.trim() && onSearch) {
        onSearch(query)
      }
    },
    [query, onSearch],
  )

  if (value !== undefined || onChange !== undefined) {
    return (
      <label className={cn('flex flex-col gap-1 text-sm', className)}>
        {label ? <span className="text-foreground-alt">{label}</span> : null}
        <span className="border-border bg-file-search-box flex items-center gap-2 rounded-md border px-2.5 py-1.5">
          <LuSearch
            aria-hidden
            className="text-foreground-alt size-4 shrink-0"
          />
          <input
            ref={setInputRef}
            type="search"
            aria-label={label ?? placeholder}
            placeholder={placeholder}
            value={value ?? ''}
            onChange={(e) => onChange?.(e.target.value)}
            onBlur={onBlur}
            className="text-foreground w-full bg-transparent text-sm outline-none"
          />
        </span>
      </label>
    )
  }

  if (!focused) {
    return (
      <Button
        type="button"
        variant="quiet"
        size="iconXs"
        aria-label="Open search"
        title="Search"
        onClick={() => {
          setFocused(true)
          focusInputSoon()
        }}
      >
        <LuSearch aria-hidden />
      </Button>
    )
  }

  return (
    <div
      className={cn(
        'bg-file-search-box flex h-6 w-48 items-center gap-1.5 rounded-md px-1 [@media(pointer:coarse)]:h-11',
        className,
      )}
    >
      <LuSearch
        aria-hidden
        className="text-foreground-alt size-4 flex-shrink-0"
      />
      <input
        ref={setInputRef}
        type="text"
        aria-label={placeholder}
        placeholder={placeholder}
        value={query}
        onChange={(e) => setQuery(e.target.value)}
        onKeyDown={handleKeyDown}
        className="text-foreground h-full w-full bg-transparent text-xs outline-none"
        onBlur={handleSearchBlur}
      />
    </div>
  )
}
