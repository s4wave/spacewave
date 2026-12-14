import { LuSendHorizontal } from 'react-icons/lu'
import {
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useReducer,
  useRef,
} from 'react'

import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { Button } from '@s4wave/web/ui/button.js'
import { cn } from '@s4wave/web/style/utils.js'

import { chatFailure, sentence } from './chat-copy.js'
import {
  clampActive,
  composeMessage,
  filterMentionOptions,
  initialComposerState,
  mentionLabel,
  mentionOptionKey,
  reduceComposer,
  type ComposedMessage,
  type MentionOption,
} from './composer-state.js'

// MessageInputProps configures one composer: the channel's, or a thread's
// reply box.
interface MessageInputProps {
  // disabled locks the composer while its channel can't take a message.
  disabled?: boolean
  // onSend sends one composed message and rejects when it didn't send.
  onSend: (message: ComposedMessage) => Promise<void>
  // people are the person IDs the mention menu offers after @.
  people?: readonly string[]
  // label names the text box.
  label?: string
  // placeholder says where the message goes.
  placeholder?: string
}

/**
 * MessageInput provides a composer that preserves a failed draft for retry
 * and completes @ mentions from the people given and the room. Enter sends
 * while the mention menu is closed; while it is open, the arrows move,
 * Enter or Tab picks and Escape closes the menu.
 */
export function MessageInput({
  disabled = false,
  onSend,
  people = [],
  label = 'Message',
  placeholder = 'Message this channel',
}: MessageInputProps) {
  // Keep the draft, its send and its mention menu in one state machine.
  const [state, dispatch] = useReducer(reduceComposer, initialComposerState)
  const ref = useRef<HTMLTextAreaElement>(null)
  const menuId = useId()

  // Return focus to the draft after a send settles.
  const restoreFocusRef = useRef(false)
  useEffect(() => {
    if (!state.sending && restoreFocusRef.current) {
      restoreFocusRef.current = false
      ref.current?.focus()
    }
  }, [state.sending])

  // Put the caret after a mention the reader picked.
  useLayoutEffect(() => {
    if (state.caret === null || !ref.current) return
    ref.current.focus()
    ref.current.setSelectionRange(state.caret, state.caret)
    dispatch({ kind: 'caret-placed' })
  }, [state.caret])

  // Derive the menu entries and the highlighted one from the @ token.
  const options = state.mention
    ? filterMentionOptions(people, state.mention.query)
    : []
  const menuOpen = options.length > 0 && !state.sending
  const active = clampActive(state.active, options.length)
  const activeOption = menuOpen ? options[active] : undefined
  const optionId = (option: MentionOption) =>
    `${menuId}-${mentionOptionKey(option)}`

  // Send once and retain a failed draft for an explicit retry.
  const canSend = state.text.trim().length > 0 && !state.sending && !disabled
  const handleSubmit = useCallback(async () => {
    const message = composeMessage(state.text, state.chosen)
    if (!message.text || state.sending || disabled) return
    dispatch({ kind: 'send' })
    try {
      await onSend(message)
      restoreFocusRef.current = true
      dispatch({ kind: 'sent' })
    } catch (error) {
      restoreFocusRef.current = true
      dispatch({
        kind: 'failed',
        error: chatFailure("Couldn't send your message", error),
      })
    }
  }, [disabled, onSend, state.chosen, state.sending, state.text])

  // Steer the open menu from the keyboard, or send on Enter.
  const handleKeyDown = useCallback(
    (event: React.KeyboardEvent<HTMLTextAreaElement>) => {
      if (activeOption) {
        switch (event.key) {
          case 'ArrowDown':
          case 'ArrowUp':
            event.preventDefault()
            dispatch({
              kind: 'move',
              delta: event.key === 'ArrowDown' ? 1 : -1,
              count: options.length,
            })
            return
          case 'Enter':
          case 'Tab':
            if (event.shiftKey) break
            event.preventDefault()
            dispatch({ kind: 'choose', option: activeOption })
            return
          case 'Escape':
            event.preventDefault()
            event.stopPropagation()
            dispatch({ kind: 'dismiss' })
            return
        }
      }
      if (event.key === 'Enter' && !event.shiftKey) {
        event.preventDefault()
        void handleSubmit()
      }
    },
    [activeOption, handleSubmit, options.length],
  )

  // Keep the composer reachable by touch in either orientation, with a
  // failed send above it until the draft changes or sends.
  return (
    <div className="border-foreground/10 bg-background-secondary/70 shrink-0 border-t">
      {state.error ? (
        <ViewerNotice
          testId="chat-send-failed"
          tone="alert"
          role="alert"
          actions={
            <Button
              variant="outline"
              size="xs"
              disabled={!canSend}
              onClick={() => void handleSubmit()}
            >
              Try again
            </Button>
          }
        >
          {sentence(state.error)} Your message is still in the box below.
        </ViewerNotice>
      ) : null}
      <div className="relative px-3 py-3 sm:px-4">
        {menuOpen ? (
          <ul
            id={menuId}
            role="listbox"
            aria-label="Mention someone"
            className="border-foreground/15 bg-background-primary absolute inset-x-3 bottom-full z-20 mb-1 max-h-60 min-w-0 overflow-x-hidden overflow-y-auto rounded-md border p-1 shadow-lg sm:inset-x-4"
          >
            {options.map((option, index) => (
              <li
                key={mentionOptionKey(option)}
                id={optionId(option)}
                role="option"
                aria-selected={index === active}
                onMouseDown={(event) => event.preventDefault()}
                onClick={() => dispatch({ kind: 'choose', option })}
                className={cn(
                  'flex min-h-9 min-w-0 cursor-pointer items-center gap-2 rounded-sm px-2 text-sm pointer-coarse:min-h-11',
                  index === active
                    ? 'bg-primary/15 text-foreground'
                    : 'text-foreground-alt hover:bg-foreground/5',
                )}
              >
                <span className="min-w-0 truncate font-medium">
                  @{mentionLabel(option)}
                </span>
                {option.kind === 'room' ? (
                  <span className="text-muted-foreground min-w-0 truncate text-xs">
                    Everyone in this channel
                  </span>
                ) : null}
              </li>
            ))}
          </ul>
        ) : null}
        <div className="border-foreground/15 bg-background-primary focus-within:border-primary/60 flex items-end gap-2 rounded-md border p-2 transition-colors">
          <textarea
            ref={ref}
            aria-label={label}
            aria-autocomplete="list"
            aria-controls={menuOpen ? menuId : undefined}
            aria-activedescendant={
              activeOption ? optionId(activeOption) : undefined
            }
            value={state.text}
            onChange={(event) =>
              dispatch({
                kind: 'edit',
                text: event.target.value,
                caret: event.target.selectionStart ?? event.target.value.length,
              })
            }
            onSelect={(event) =>
              dispatch({
                kind: 'caret',
                caret: event.currentTarget.selectionStart ?? 0,
              })
            }
            onBlur={() => dispatch({ kind: 'dismiss' })}
            onKeyDown={handleKeyDown}
            placeholder={placeholder}
            rows={1}
            disabled={state.sending || disabled}
            className="text-foreground placeholder:text-muted-foreground max-h-32 min-h-11 min-w-0 flex-1 resize-none bg-transparent p-2 text-sm leading-5 outline-none disabled:cursor-not-allowed disabled:opacity-60 sm:pointer-fine:min-h-9"
          />
          <button
            type="button"
            aria-label={state.sending ? 'Sending message' : 'Send message'}
            disabled={!canSend}
            onClick={() => void handleSubmit()}
            className="bg-primary text-primary-foreground hover:bg-primary/90 focus-visible:ring-primary focus-visible:ring-offset-background flex size-11 shrink-0 items-center justify-center rounded-sm transition-colors focus-visible:ring-2 focus-visible:ring-offset-2 disabled:cursor-not-allowed disabled:opacity-35 sm:pointer-fine:size-9"
          >
            <LuSendHorizontal className="size-4" aria-hidden="true" />
          </button>
        </div>
        <p className="text-muted-foreground mt-1.5 hidden px-1 text-xs sm:pointer-fine:block">
          Enter to send · Shift+Enter for a new line · @ to mention
        </p>
      </div>
    </div>
  )
}
