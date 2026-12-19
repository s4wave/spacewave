import {
  SpaceContainerContext,
  type SpaceContainerContextValue,
} from '@s4wave/web/contexts/space-container-context.js'

/**
 * EditorAccess is what the Space lets the person do with an OS Config:
 * pending until the Space's sharing snapshot arrives, then reader or writer.
 * OSEditor.tla's access variable; a pending person sees no write press.
 */
export type EditorAccess = 'pending' | 'reader' | 'writer'

/**
 * editorAccess reads the person's access from the Space container: pending
 * while there is no container or its sharing snapshot has not arrived, a
 * writer when the Space lets them change objects (a writer or owner on a
 * Space with roles, as app/space/permissions.ts decides), and a reader
 * otherwise.
 */
function editorAccess(
  space: Pick<
    SpaceContainerContextValue,
    'spaceSharingState' | 'canDeleteObjects'
  > | null,
): EditorAccess {
  if (!space?.spaceSharingState) return 'pending'
  return space.canDeleteObjects ? 'writer' : 'reader'
}

/** useEditorAccess follows the person's access to the current Space. */
export function useEditorAccess(): EditorAccess {
  return editorAccess(SpaceContainerContext.useContextSafe())
}
