import { useBldrContext } from '@aptre/bldr-react'

// useHasCliTerminal reports whether this window can run the built-in terminal.
// The page `spacewave serve` hands out has no runtime of its own to run it in,
// so that page offers the command line on the computer instead.
export function useHasCliTerminal(): boolean {
  return !!useBldrContext()?.webDocument
}
