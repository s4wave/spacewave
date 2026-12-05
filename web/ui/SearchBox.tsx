import { useState, useRef, useCallback, type KeyboardEvent } from 'react'
import { LuSearch } from 'react-icons/lu'
import { cn } from '../style/utils.js'
import { Button } from './button.js'

interface SearchBoxProps {
  placeholder?: string
  className?: string
  focusOnMount?: boolean
  onSearch?: (query: string) => void
  onBlur?: () => void
}

// SearchBox is a search icon button that expands into a search input. The
// collapsed button matches the other toolbar icon buttons.
export function SearchBox({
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
