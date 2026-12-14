import { LuArrowLeft, LuX } from 'react-icons/lu'
import { useCallback, useMemo } from 'react'

import type { ChatMessageInfo } from '@s4wave/sdk/chat/rpc/rpc.pb.js'

import type { ChatThreadSummary } from './channel-timelines.js'
import { messageBody } from './chat-copy.js'
import type { ComposedMessage } from './composer-state.js'
import { MessageInput } from './MessageInput.js'
import { MessageList } from './MessageList.js'

// ThreadPanelProps configures the open thread: its root, its replies and
// its reply box.
interface ThreadPanelProps {
  // rootKey is the object key of the thread root.
  rootKey: string
  // root is the thread root, undefined when the history doesn't hold it.
  root: ChatMessageInfo | undefined
  // thread is the thread's replies, undefined before the first reply.
  thread: ChatThreadSummary | undefined
  // people are the person IDs the reply box offers as mentions.
  people: readonly string[]
  // disabled locks the reply box while the channel can't take a message.
  disabled: boolean
  // onSend sends one reply into the thread.
  onSend: (message: ComposedMessage) => Promise<void>
  // onClose returns to the channel.
  onClose: () => void
  // onAtLatestChange reports when the reader reaches or leaves the newest
  // reply.
  onAtLatestChange: (atLatest: boolean) => void
}

/**
 * ThreadPanel shows one thread, its root first, and sends replies into it.
 * In a narrow pane it covers the channel with a back button; in a wide pane
 * it sits beside the channel with a close button. Escape returns to the
 * channel either way.
 */
export function ThreadPanel({
  rootKey,
  root,
  thread,
  people,
  disabled,
  onSend,
  onClose,
  onAtLatestChange,
}: ThreadPanelProps) {
  // Show the root above its replies in history order.
  const messages = useMemo(
    () => [...(root ? [root] : []), ...(thread?.replies ?? [])],
    [root, thread],
  )
  const count = thread?.replies.length ?? 0
  const replies =
    count === 0
      ? 'No replies yet'
      : count === 1
        ? '1 reply'
        : `${count} replies`
  const rootText = root ? messageBody(root).text : ''

  // Close the thread on Escape from anywhere inside it.
  const handleKeyDown = useCallback(
    (event: React.KeyboardEvent<HTMLElement>) => {
      if (event.key !== 'Escape' || event.defaultPrevented) return
      event.preventDefault()
      onClose()
    },
    [onClose],
  )

  return (
    <aside
      aria-label="Thread"
      onKeyDown={handleKeyDown}
      className="bg-background-primary border-foreground/10 absolute inset-0 z-10 flex min-h-0 min-w-0 flex-col @3xl:static @3xl:z-auto @3xl:w-96 @3xl:shrink-0 @3xl:border-l"
    >
      <header className="border-foreground/10 flex min-w-0 shrink-0 items-center gap-2 border-b px-2 py-1.5">
        <button
          type="button"
          aria-label="Back to channel"
          onClick={onClose}
          className="text-foreground-alt hover:bg-foreground/5 focus-visible:ring-primary flex size-11 shrink-0 items-center justify-center rounded-sm outline-none focus-visible:ring-2 @3xl:hidden"
        >
          <LuArrowLeft className="size-4" aria-hidden="true" />
        </button>
        <div className="min-w-0 flex-1 px-1">
          <h2 className="text-foreground truncate text-sm font-semibold">
            Thread
          </h2>
          <p className="text-muted-foreground truncate text-xs">
            {replies}
            {rootText ? ` · ${rootText}` : ''}
          </p>
        </div>
        <button
          type="button"
          aria-label="Close thread"
          onClick={onClose}
          className="text-foreground-alt hover:bg-foreground/5 focus-visible:ring-primary hidden size-9 shrink-0 items-center justify-center rounded-sm outline-none focus-visible:ring-2 @3xl:flex"
        >
          <LuX className="size-4" aria-hidden="true" />
        </button>
      </header>
      <MessageList
        key={rootKey}
        messages={messages}
        label="Thread messages"
        onAtLatestChange={onAtLatestChange}
      />
      <MessageInput
        disabled={disabled}
        onSend={onSend}
        people={people}
        label="Reply"
        placeholder="Reply in thread"
      />
    </aside>
  )
}
