import type { KeyboardEvent } from 'react'

const moves = new Set([
  'ArrowDown',
  'ArrowUp',
  'Home',
  'End',
  'PageUp',
  'PageDown',
])

/**
 * moveMenuFocus moves a Radix menu's focus within the key press itself. Radix
 * moves it in a timer, which Chromium can run after the next key, so a quick
 * ArrowDown then Enter would pick the item before the move. Pass it as the
 * content's onKeyDownCapture. It handles only a move from one of that
 * content's own items; Radix handles every other key.
 */
export function moveMenuFocus(e: KeyboardEvent<HTMLElement>, loop?: boolean) {
  if (e.defaultPrevented || !moves.has(e.key)) return
  if (e.metaKey || e.ctrlKey || e.altKey || e.shiftKey) return

  // A portaled submenu's keys pass through its parent menu in React's tree.
  const menu = e.currentTarget
  const items = [
    ...menu.querySelectorAll<HTMLElement>(
      '[data-radix-collection-item]:not([data-disabled])',
    ),
  ].filter((item) => item.closest('[data-radix-menu-content]') === menu)
  const from = items.findIndex((item) => item === e.target)
  if (from < 0) return

  // Radix skips a key whose default is already prevented.
  e.preventDefault()
  const last = items.length - 1
  let to: number
  switch (e.key) {
    case 'ArrowDown':
      to = from < last ? from + 1 : loop ? 0 : last
      break
    case 'ArrowUp':
      to = from > 0 ? from - 1 : loop ? last : 0
      break
    case 'End':
    case 'PageDown':
      to = last
      break
    default:
      to = 0
  }
  items[to].focus()
}
