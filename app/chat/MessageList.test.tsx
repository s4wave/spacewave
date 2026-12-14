import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import { MessageList } from './MessageList.js'

afterEach(cleanup)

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
})
