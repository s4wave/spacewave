import { useCallback } from 'react'
import { useLexicalComposerContext } from '@lexical/react/LexicalComposerContext'
import { TOGGLE_LINK_COMMAND } from '@lexical/link'

import { TextInputDialog } from '../NoteDialogs.js'

interface LinkDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
}

// LinkDialog asks for a web URL and links the editor's selection to it.
export function LinkDialog({ open, onOpenChange }: LinkDialogProps) {
  const [editor] = useLexicalComposerContext()

  const confirmLink = useCallback(
    (url: string) => {
      if (!/^https?:\/\//i.test(url)) return
      editor.dispatchCommand(TOGGLE_LINK_COMMAND, url)
      onOpenChange(false)
    },
    [editor, onOpenChange],
  )

  return (
    <TextInputDialog
      open={open}
      title="Insert link"
      label="URL"
      placeholder="https://example.com"
      confirmLabel="Apply link"
      requireValue
      onOpenChange={onOpenChange}
      onConfirm={confirmLink}
    />
  )
}
