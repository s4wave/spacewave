import { LuCornerDownRight, LuMessageCircle } from 'react-icons/lu'
import { useCallback, useEffect, useMemo, useRef } from 'react'

import type { ChatMessageInfo } from '@s4wave/sdk/chat/rpc/rpc.pb.js'
import { cn } from '@s4wave/web/style/utils.js'

import {
  messageBody,
  messageTime,
  messageTimeFull,
  replyPreview,
  senderLabel,
} from './chat-copy.js'

// MessageList renders channel history and follows new messages while the
// reader remains at the bottom.
export function MessageList({ messages }: { messages: ChatMessageInfo[] }) {
  const containerRef = useRef<HTMLDivElement>(null)
  const wasAtBottomRef = useRef(true)

  useEffect(() => {
    if (wasAtBottomRef.current && containerRef.current) {
      containerRef.current.scrollTop = containerRef.current.scrollHeight
    }
  }, [messages.length])

  const handleScroll = useCallback(() => {
    const element = containerRef.current
    if (!element) return
    wasAtBottomRef.current =
      element.scrollHeight - element.scrollTop - element.clientHeight < 40
  }, [])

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
      aria-label="Channel messages"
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
              previous?.author === message.author
            const body = messageBody(message)
            return (
              <article
                key={message.objectKey}
                className={cn(
                  'min-w-0',
                  grouped ? 'pt-0.5 pl-11' : 'flex gap-3 pt-4 first:pt-0',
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
                </div>
              </article>
            )
          })}
        </div>
      )}
    </div>
  )
}
