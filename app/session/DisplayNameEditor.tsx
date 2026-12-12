import { Button } from '@s4wave/web/ui/button.js'
import { Input } from '@s4wave/web/ui/input.js'

import type { DisplayNameEditor } from './display-name-editor.js'

export type {
  DisplayNameEditState,
  DisplayNameEditor,
} from './display-name-editor.js'

// focusField moves focus into the name field when a person opens it.
function focusField(el: HTMLInputElement | null) {
  el?.focus()
}

// DisplayNameForm renders the name input with its save and cancel actions for
// an editor past the viewing state.
export function DisplayNameForm(props: {
  editor: DisplayNameEditor
  inputId?: string
  label: string
}) {
  const { editor } = props
  const state = editor.state
  if (state.kind === 'viewing') return null
  const saving = state.kind === 'saving'
  return (
    <div className="min-w-0 flex-1">
      <div className="flex flex-wrap items-center gap-2">
        <Input
          className="min-w-40 flex-1"
          id={props.inputId}
          value={state.draft}
          ref={focusField}
          disabled={saving}
          onChange={(e) => editor.edit(e.target.value)}
          onClick={(e) => e.stopPropagation()}
          onKeyDown={(e) => {
            e.stopPropagation()
            if (e.nativeEvent.isComposing) return
            if (e.key === 'Enter') {
              e.preventDefault()
              editor.save()
            }
            if (e.key === 'Escape') {
              e.preventDefault()
              editor.cancel()
            }
          }}
          placeholder="Name this local account"
          aria-label={props.label}
          variant="displayName"
        />
        <div className="ml-auto flex gap-1">
          <Button
            variant="brandGhost"
            size="sm"
            className="min-w-16"
            onClick={(e) => {
              e.stopPropagation()
              editor.save()
            }}
            disabled={!editor.changed || saving}
          >
            {saving ? 'Saving…' : 'Save'}
          </Button>
          <Button
            variant="ghost"
            size="sm"
            onClick={(e) => {
              e.stopPropagation()
              editor.cancel()
            }}
            disabled={saving}
          >
            Cancel
          </Button>
        </div>
      </div>
      {state.kind === 'failed' && (
        <div className="text-destructive mt-1 text-xs" role="alert">
          {state.error}. Press Save to try again.
        </div>
      )}
    </div>
  )
}
