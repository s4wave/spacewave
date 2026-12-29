import { useCallback, useMemo } from 'react'

import type { Editor, Keymap } from '@s4wave/code/CodeView.js'
import { usePromise } from '@s4wave/web/hooks/usePromise.js'
import {
  useParentStateNamespace,
  useStateAtom,
  type StateNamespace,
} from '@s4wave/web/state/state.js'

const codeEditorNamespacePath = ['session', 'code-editor'] as const

/** CodeVimHost provides optional ex-command hooks for the lazy-loaded Vim keymap. */
export interface CodeVimHost {
  /** command handles ex commands Vim does not know, such as w or q. */
  command?: (line: string) => boolean
}

/** LazyVimKeymapResult holds the lazy-loaded Vim keymap factory when enabled. */
export interface LazyVimKeymapResult {
  keymap: ((editor: Editor) => Keymap) | undefined
  loading: boolean
}

/**
 * useCodeVimMode reads and updates the account preference for Vim modal
 * keybindings in code viewers. It defaults to false so ordinary non-Vim
 * editing stays active and the Vim module stays unloaded until toggled on.
 */
export function useCodeVimMode(): [boolean, (enabled: boolean) => void] {
  const parent = useParentStateNamespace()
  const namespace = useMemo<StateNamespace>(
    () => ({
      namespace: [...codeEditorNamespacePath],
      stateAtom: parent.stateAtom,
      stateAtomAccessor: parent.stateAtomAccessor,
    }),
    [parent.stateAtom, parent.stateAtomAccessor],
  )
  return useStateAtom<boolean>(namespace, 'vimMode', false)
}

/**
 * useLazyVimKeymap dynamically imports @s4wave/code/vim only when enabled is
 * true. When disabled it returns undefined without requesting the Vim chunk.
 */
export function useLazyVimKeymap(
  enabled: boolean,
  host?: CodeVimHost,
): LazyVimKeymapResult {
  const loadVim = useCallback(
    () => (enabled ? import('@s4wave/code/vim.js') : undefined),
    [enabled],
  )
  const { data: vimModule, loading } = usePromise(loadVim)
  const keymap = useMemo(
    () =>
      enabled && vimModule
        ? (editor: Editor) => vimModule.vim(editor, host)
        : undefined,
    [enabled, vimModule, host],
  )
  return { keymap, loading: enabled && loading }
}
