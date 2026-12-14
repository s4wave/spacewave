import { useCallback } from 'react'

import { Input } from '@s4wave/web/ui/input.js'

interface KvKeyListToolbarProps {
  prefix: string
  onPrefixChange: (prefix: string) => void
}

// KvKeyListToolbar renders the prefix filter for the key list. The filter
// narrows the watched list as the person types, and shrinks with the pane.
export function KvKeyListToolbar({
  prefix,
  onPrefixChange,
}: KvKeyListToolbarProps) {
  const handlePrefixChange = useCallback(
    (event: React.ChangeEvent<HTMLInputElement>) => {
      onPrefixChange(event.target.value)
    },
    [onPrefixChange],
  )

  return (
    <div className="border-foreground/8 viewer-inset-x flex shrink-0 items-center gap-2 border-b py-1.5">
      <Input
        value={prefix}
        onChange={handlePrefixChange}
        placeholder="Keys starting with…"
        aria-label="Show keys starting with"
        variant="toolbar"
        className="min-w-0 flex-1"
      />
    </div>
  )
}
