import { useCallback, useRef, useState } from 'react'

import { useAbortSignal } from '@aptre/bldr-react'
import {
  useUnixFSHandle,
  useUnixFSHandleTextContent,
  type useUnixFSRootHandle,
} from '@s4wave/web/hooks/useUnixFSHandle.js'
import {
  useStateAtom,
  type useStateNamespace,
} from '@s4wave/web/state/state.js'
import { toast } from '@s4wave/web/ui/toast.js'
import { useSaveHold } from '@s4wave/app/sobject/space-replay.js'

/**
 * useDocPage tracks the selected page and its edit session. The selected page
 * and editing mode persist in the viewer's state namespace.
 */
export function useDocPage(
  ns: ReturnType<typeof useStateNamespace>,
  rootHandle: ReturnType<typeof useUnixFSRootHandle>,
) {
  const [selectedPage, setSelectedPage] = useStateAtom<string>(
    ns,
    'selectedPage',
    '',
  )
  const [editing, setEditing] = useStateAtom<boolean>(ns, 'editing', false)
  const [editContent, setEditContent] = useState<string | null>(null)
  const fileHandle = useUnixFSHandle(rootHandle, selectedPage)
  const textResource = useUnixFSHandleTextContent(fileHandle)
  const saveHold = useSaveHold()
  // closed is aborted once the viewer unmounts. saving is set while a save is
  // in flight, so a second press sends no second write for the same draft.
  const closed = useAbortSignal([])
  const saving = useRef(false)

  const selectPage = useCallback(
    (name: string) => {
      setSelectedPage(name)
      setEditing(false)
      setEditContent(null)
    },
    [setSelectedPage, setEditing],
  )

  const toggleEdit = useCallback(async () => {
    if (!editing) {
      setEditContent(textResource.value ?? '')
      setEditing(true)
      return
    }
    // Keep editing while the Space takes no writes, so the edits stay.
    if (editContent !== null && saveHold) {
      toast.info(saveHold)
      return
    }
    // Save on exit from edit mode, and keep editing if the save fails: the
    // Space's replay may enter a wait between this check and the commit.
    // Hold the file and the root above it until the Space decides the save.
    // The save waits while the Space opens, so closing the viewer neither drops
    // the save nor releases the file and root handles. A closed viewer shows a
    // failure in a toast.
    const root = rootHandle.value
    const handle = fileHandle.value
    if (editContent !== null && root && handle) {
      if (saving.current || root.released || handle.released) return
      saving.current = true
      const heldRoot = root.hold()
      const held = handle.hold()
      const encoded = new TextEncoder().encode(editContent)
      try {
        await held.writeAt(0n, encoded)
        await held.truncate(BigInt(encoded.byteLength))
        await held.sync()
      } catch {
        toast.error(
          closed.aborted
            ? `Your edits to ${selectedPage} were not saved.`
            : 'Not saved. Your edits are still here.',
        )
        return
      } finally {
        held.release()
        heldRoot.release()
        saving.current = false
      }
    }
    setEditContent(null)
    setEditing(false)
  }, [
    editing,
    editContent,
    saveHold,
    closed,
    selectedPage,
    rootHandle.value,
    fileHandle.value,
    textResource.value,
    setEditing,
  ])

  const cancelEdit = useCallback(() => {
    setEditContent(null)
    setEditing(false)
  }, [setEditing])

  return {
    selectedPage,
    editing,
    editContent,
    setEditContent,
    textResource,
    selectPage,
    toggleEdit,
    cancelEdit,
  }
}
