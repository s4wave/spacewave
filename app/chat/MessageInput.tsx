import { LuSendHorizontal } from 'react-icons/lu'
import { useCallback, useEffect, useRef, useState } from 'react'

import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { Button } from '@s4wave/web/ui/button.js'

import { chatFailure, sentence } from './chat-copy.js'

interface MessageInputProps {
  disabled?: boolean
  onSend: (text: string) => Promise<void>
}

/** MessageInput provides the channel composer and preserves a failed draft for retry. */
export function MessageInput({ disabled = false, onSend }: MessageInputProps) {
  // Keep the draft and focus restoration with the send operation.
  const [state, setState] = useState({ text: '', sending: false, error: '' })
  const ref = useRef<HTMLTextAreaElement>(null)
  const restoreFocusRef = useRef(false)
  useEffect(() => {
    if (!state.sending && restoreFocusRef.current) {
      restoreFocusRef.current = false
      ref.current?.focus()
    }
  }, [state.sending])

  // Send once and retain a failed draft for an explicit retry.
  const canSend = state.text.trim().length > 0 && !state.sending && !disabled

  const handleSubmit = useCallback(async () => {
    const trimmed = state.text.trim()
    if (!trimmed || state.sending || disabled) return
    setState((current) => ({ ...current, sending: true, error: '' }))
    try {
      await onSend(trimmed)
      restoreFocusRef.current = true
      setState({ text: '', sending: false, error: '' })
    } catch (error) {
      restoreFocusRef.current = true
      setState((current) => ({
        ...current,
        sending: false,
        error: chatFailure("Couldn't send your message", error),
      }))
    }
  }, [disabled, onSend, state.sending, state.text])

  const handleKeyDown = useCallback(
    (event: React.KeyboardEvent<HTMLTextAreaElement>) => {
      if (event.key === 'Enter' && !event.shiftKey) {
        event.preventDefault()
        void handleSubmit()
      }
    },
    [handleSubmit],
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
      <div className="px-3 py-3 sm:px-4">
        <div className="border-foreground/15 bg-background-primary focus-within:border-primary/60 flex items-end gap-2 rounded-md border p-2 transition-colors">
          <textarea
            ref={ref}
            aria-label="Message"
            value={state.text}
            onChange={(event) =>
              setState((current) => ({
                ...current,
                text: event.target.value,
                error: '',
              }))
            }
            onKeyDown={handleKeyDown}
            placeholder="Message this channel"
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
          Enter to send · Shift+Enter for a new line
        </p>
      </div>
    </div>
  )
}
