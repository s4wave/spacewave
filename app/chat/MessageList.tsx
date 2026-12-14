import {
  LuCornerDownRight,
  LuMessageCircle,
  LuMessageSquareReply,
  LuMessagesSquare,
} from 'react-icons/lu'
import { useCallback, useEffect, useMemo, useRef } from 'react'

import type { ChatMessageInfo } from '@s4wave/sdk/chat/rpc/rpc.pb.js'
import { isReadableMessage } from '@s4wave/sdk/chat/room-summary.js'
import { cn } from '@s4wave/web/style/utils.js'

import type { ChatThreadSummary } from './channel-timelines.js'
import {
  messageBody,
  messageTime,
  messageTimeFull,
  replyPreview,
  senderLabel,
} from './chat-copy.js'

// MessageListProps configures one scrolling history: the channel's main
// timeline, or one thread.
interface MessageListProps {
  // messages is the history to show in index order.
  messages: ChatMessageInfo[]
  // label names the list for assistive technology.
  label?: string
  // threads maps a root key to its thread, for the reply summary under each
  // root. A list without threads offers no thread actions.
  threads?: ReadonlyMap<string, ChatThreadSummary>
  // openThreadKey is the root of the thread open beside the list.
  openThreadKey?: string | null
  // onOpenThread opens the thread rooted at a message.
  onOpenThread?: (rootKey: string) => void
  // onAtLatestChange reports when the reader reaches or leaves the newest
  // message.
  onAtLatestChange?: (atLatest: boolean) => void
}

// atLatestSlack is how far above the bottom, in pixels, still counts as
// resting at the newest message.
const atLatestSlack = 40

// MessageList renders a history and follows new messages while the reader
// remains at the bottom. A list given threads summarizes each thread under
// its root and opens it.
export function MessageList({
  messages,
  label = 'Channel messages',
  threads,
  openThreadKey = null,
  onOpenThread,
  onAtLatestChange,
}: MessageListProps) {
  // Follow the newest message while the reader rests at the bottom.
  const containerRef = useRef<HTMLDivElement>(null)
  const wasAtBottomRef = useRef(true)
  useEffect(() => {
    if (wasAtBottomRef.current && containerRef.current) {
      containerRef.current.scrollTop = containerRef.current.scrollHeight
    }
  }, [messages.length])

  // Report each move to or away from the newest message once.
  const handleScroll = useCallback(() => {
    const element = containerRef.current
    if (!element) return
    const atBottom =
      element.scrollHeight - element.scrollTop - element.clientHeight <
      atLatestSlack
    if (atBottom === wasAtBottomRef.current) return
    wasAtBottomRef.current = atBottom
    onAtLatestChange?.(atBottom)
  }, [onAtLatestChange])

  // Index the history by key so a reply finds the message it answers.
  const byKey = useMemo(() => {
    const map = new Map<string, ChatMessageInfo>()
    for (const message of messages) {
      if (message.objectKey) map.set(message.objectKey, message)
    }
    return map
  }, [messages])

  return (
    <div
      ref={containerRef}
      onScroll={handleScroll}
      aria-label={label}
      className="min-h-0 flex-1 overflow-x-hidden overflow-y-auto overscroll-contain px-3 py-4 sm:px-5"
    >
      {messages.length === 0 ? (
        <div className="mx-auto flex h-full max-w-sm flex-col items-center justify-center px-4 py-12 text-center">
          <div className="bg-background-tertiary text-brand mb-4 flex size-11 items-center justify-center rounded-full">
            <LuMessageCircle className="size-5" aria-hidden="true" />
          </div>
          <h2 className="text-foreground text-sm font-semibold">
            Start the conversation
          </h2>
          <p className="text-muted-foreground mt-1.5 text-sm leading-5">
            No one has written here yet. Send the first message to everyone who
            can open this channel.
          </p>
        </div>
      ) : (
        <div className="mx-auto flex w-full max-w-3xl min-w-0 flex-col gap-1">
          {messages.map((message, index) => {
            const previous = messages[index - 1]
            const reply = message.replyToKey
              ? replyPreview(byKey.get(message.replyToKey))
              : ''
            const grouped =
              !reply &&
              previous?.senderPeerId === message.senderPeerId &&
              previous?.author === message.author &&
              !threads?.has(previous?.objectKey ?? '')
            const body = messageBody(message)
            const key = message.objectKey ?? ''
            const thread = threads?.get(key)
            const canStartThread =
              Boolean(threads && onOpenThread && key) &&
              !thread &&
              isReadableMessage(message)
            return (
              <article
                key={message.objectKey}
                className={cn(
                  'group flex min-w-0 gap-3',
                  grouped ? 'pt-0.5 pl-11' : 'pt-4 first:pt-0',
                )}
              >
                {!grouped && (
                  <div
                    aria-hidden="true"
                    className="bg-background-tertiary text-foreground-alt flex size-8 shrink-0 items-center justify-center rounded-full text-xs font-semibold uppercase"
                  >
                    {(message.senderPeerId || '?').slice(0, 1)}
                  </div>
                )}
                <div className="min-w-0 flex-1">
                  {!grouped && (
                    <div className="mb-0.5 flex min-w-0 flex-wrap items-baseline gap-x-2">
                      <span
                        className="text-foreground-alt max-w-full min-w-0 truncate text-xs font-semibold"
                        title={message.senderPeerId || undefined}
                      >
                        {senderLabel(message.senderPeerId)}
                      </span>
                      {message.author ? (
                        <span className="text-muted-foreground max-w-full min-w-0 truncate text-xs">
                          via {message.author}
                        </span>
                      ) : null}
                      <time
                        className="text-muted-foreground shrink-0 text-xs"
                        dateTime={message.createdAt?.toISOString()}
                        title={messageTimeFull(message.createdAt)}
                      >
                        {messageTime(message.createdAt)}
                      </time>
                    </div>
                  )}
                  {reply ? (
                    <p className="text-muted-foreground mb-0.5 flex min-w-0 items-center gap-1 text-xs">
                      <LuCornerDownRight
                        className="size-3 shrink-0"
                        aria-hidden="true"
                      />
                      <span className="min-w-0 truncate">{reply}</span>
                    </p>
                  ) : null}
                  <p
                    className={cn(
                      'text-sm leading-6 wrap-anywhere whitespace-pre-wrap',
                      body.muted
                        ? 'text-muted-foreground italic'
                        : 'text-foreground',
                    )}
                  >
                    {body.text}
                  </p>
                  {thread && onOpenThread ? (
                    <ThreadSummaryButton
                      thread={thread}
                      open={openThreadKey === key}
                      onOpen={onOpenThread}
                    />
                  ) : null}
                </div>
                {canStartThread && onOpenThread ? (
                  <button
                    type="button"
                    aria-label="Reply in thread"
                    title="Reply in thread"
                    onClick={() => onOpenThread(key)}
                    className="text-muted-foreground hover:bg-foreground/5 hover:text-foreground focus-visible:ring-primary flex size-8 shrink-0 items-center justify-center self-start rounded-sm transition-opacity outline-none focus-visible:opacity-100 focus-visible:ring-2 pointer-fine:opacity-0 pointer-fine:group-hover:opacity-100"
                  >
                    <LuMessageSquareReply
                      className="size-4"
                      aria-hidden="true"
                    />
                  </button>
                ) : null}
              </article>
            )
          })}
        </div>
      )}
    </div>
  )
}

// ThreadSummaryButton says how many replies a thread holds and when the
// last one came, and opens the thread.
function ThreadSummaryButton({
  thread,
  open,
  onOpen,
}: {
  thread: ChatThreadSummary
  open: boolean
  onOpen: (rootKey: string) => void
}) {
  const count = thread.replies.length
  const replies = count === 1 ? '1 reply' : `${count} replies`
  const latest = thread.replies.at(-1)
  const when = messageTime(latest?.createdAt)
  const last = when ? `Last reply ${when}` : ''
  return (
    <button
      type="button"
      aria-expanded={open}
      aria-label={
        last ? `Open thread, ${replies}, ${last}` : `Open thread, ${replies}`
      }
      onClick={() => onOpen(thread.rootKey)}
      className={cn(
        'hover:bg-foreground/5 focus-visible:ring-primary mt-1 -ml-1.5 flex max-w-full min-w-0 items-center gap-1.5 rounded-sm px-1.5 py-1 text-xs outline-none focus-visible:ring-2 pointer-coarse:min-h-11',
        open && 'bg-foreground/5',
      )}
    >
      <LuMessagesSquare
        className="text-brand size-3.5 shrink-0"
        aria-hidden="true"
      />
      <span className="text-brand shrink-0 font-semibold">{replies}</span>
      {latest ? (
        <span className="text-muted-foreground min-w-0 truncate">
          {senderLabel(latest.senderPeerId)}
          {when ? ` · ${when}` : ''}
        </span>
      ) : null}
    </button>
  )
}
