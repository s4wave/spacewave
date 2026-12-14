import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import type { ChatMessageInfo } from '@s4wave/sdk/chat/rpc/rpc.pb.js'
import { buildTextEvent } from '@s4wave/sdk/chat/text-event.js'

import { splitTimelines } from './channel-timelines.js'
import { MessageList } from './MessageList.js'

afterEach(cleanup)

// threadedHistory is a channel where bob and carol answer alice's question
// in a thread, beside a message nobody answered.
const threadedHistory: ChatMessageInfo[] = [
  {
    objectKey: 'chat/general/message/0',
    index: 0n,
    senderPeerId: 'peer-alice',
    text: 'Who ships tonight?',
    createdAt: new Date('2026-08-11T12:00:00Z'),
  },
  {
    objectKey: 'chat/general/message/1',
    index: 1n,
    senderPeerId: 'peer-bob',
    content: buildTextEvent({
      body: 'I can',
      thread: {
        rootKey: 'chat/general/message/0',
        fallbackReplyKey: 'chat/general/message/0',
      },
    }),
    createdAt: new Date('2026-08-11T12:05:00Z'),
  },
  {
    objectKey: 'chat/general/message/2',
    index: 2n,
    senderPeerId: 'peer-alice',
    text: 'Lunch?',
    createdAt: new Date('2026-08-11T12:10:00Z'),
  },
  {
    objectKey: 'chat/general/message/3',
    index: 3n,
    senderPeerId: 'peer-carol',
    content: buildTextEvent({
      body: 'Me too',
      thread: {
        rootKey: 'chat/general/message/0',
        fallbackReplyKey: 'chat/general/message/1',
      },
    }),
    createdAt: new Date('2026-08-11T12:20:00Z'),
  },
]

describe('MessageList', () => {
  it('settles an empty channel with an actionable first-message state', () => {
    render(<MessageList messages={[]} />)
    expect(screen.getByText('Start the conversation')).toBeDefined()
    expect(screen.getByLabelText('Channel messages')).toBeDefined()
  })

  it('renders persisted sender identity, text, and time', () => {
    render(
      <MessageList
        messages={[
          {
            objectKey: 'message/1',
            senderPeerId: 'peer-123456789012345',
            text: 'hello',
            createdAt: new Date('2026-08-11T12:30:00Z'),
            replyToKey: '',
          },
        ]}
      />,
    )
    expect(screen.getByText('peer-12…12345')).toBeDefined()
    expect(screen.getByText('hello')).toBeDefined()
    expect(document.querySelector('time')?.textContent).toBeTruthy()
    expect(document.querySelector('time')?.getAttribute('datetime')).toBe(
      '2026-08-11T12:30:00.000Z',
    )
  })

  it('explains removed messages and names the message a reply answers', () => {
    render(
      <MessageList
        messages={[
          {
            objectKey: 'message/1',
            senderPeerId: 'peer-a',
            text: 'first',
            createdAt: new Date(),
            replyToKey: '',
          },
          {
            objectKey: 'message/2',
            senderPeerId: 'peer-a',
            text: '',
            redactedByKey: 'message/9',
            createdAt: new Date(),
            replyToKey: '',
          },
          {
            objectKey: 'message/3',
            senderPeerId: 'peer-b',
            author: 'helper-bot',
            text: 'answer',
            createdAt: new Date(),
            replyToKey: 'message/1',
          },
        ]}
      />,
    )
    expect(screen.getByText('This message was removed.')).toBeDefined()
    expect(screen.getByText('Reply to peer-a: first')).toBeDefined()
    expect(screen.getByText('via helper-bot')).toBeDefined()
  })

  it('summarizes a thread under its root and opens it', () => {
    // Show the main timeline with its one thread.
    const onOpenThread = vi.fn()
    const timelines = splitTimelines(threadedHistory)
    render(
      <MessageList
        messages={timelines.main}
        threads={timelines.threads}
        onOpenThread={onOpenThread}
      />,
    )

    // The replies stay out of the timeline; the root counts them and names
    // the last writer.
    expect(screen.queryByText('I can')).toBeNull()
    expect(screen.queryByText('Me too')).toBeNull()
    const summary = screen.getByRole('button', {
      name: /^Open thread, 2 replies, Last reply /,
    })
    expect(summary.getAttribute('aria-expanded')).toBe('false')
    expect(summary.textContent).toContain('2 replies')
    expect(summary.textContent).toContain('peer-carol')

    // The summary opens the thread on its root.
    fireEvent.click(summary)
    expect(onOpenThread).toHaveBeenCalledWith('chat/general/message/0')
  })

  it('offers to start a thread only on messages without one', () => {
    // Show the timeline with the thread already open.
    const onOpenThread = vi.fn()
    const timelines = splitTimelines(threadedHistory)
    render(
      <MessageList
        messages={timelines.main}
        threads={timelines.threads}
        openThreadKey="chat/general/message/0"
        onOpenThread={onOpenThread}
      />,
    )

    // The open thread's summary reads expanded.
    expect(
      screen
        .getByRole('button', { name: /^Open thread/ })
        .getAttribute('aria-expanded'),
    ).toBe('true')

    // Only the unanswered message offers Reply in thread, and it opens a
    // thread on that message.
    const start = screen.getAllByRole('button', { name: 'Reply in thread' })
    expect(start).toHaveLength(1)
    fireEvent.click(start[0])
    expect(onOpenThread).toHaveBeenCalledWith('chat/general/message/2')
  })

  it('offers no thread actions in a list without threads', () => {
    render(<MessageList messages={threadedHistory} label="Thread messages" />)
    expect(screen.getByLabelText('Thread messages')).toBeDefined()
    expect(screen.getByText('I can')).toBeDefined()
    expect(screen.queryByRole('button', { name: 'Reply in thread' })).toBeNull()
  })
})
