import {
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { ChatRoomList } from './ChatRoomList.js'
import {
  badgeCount,
  nextRowIndex,
  roomListSummary,
} from './room-list-format.js'
import type { ChatRoomListView, ChatRoomRow } from './room-list-state.js'

afterEach(cleanup)

// row builds a ready room row.
function row(fields: Partial<ChatRoomRow> & { id: string }): ChatRoomRow {
  return {
    spaceId: 'space-a',
    spaceName: 'Aperture',
    channelKey: 'chat/general',
    name: 'General',
    topic: '',
    status: 'ready',
    unreadCount: 0,
    mentionCount: 0,
    unreadExact: true,
    lastMessage: null,
    lastActivityAt: null,
    ...fields,
  }
}

// readyView lists rows with their totals.
function readyView(rows: ChatRoomRow[]): ChatRoomListView {
  return {
    status: 'ready',
    rows,
    failedSpaces: [],
    unreadRooms: rows.filter((r) => r.unreadCount > 0).length,
    mentionCount: rows.reduce((sum, r) => sum + r.mentionCount, 0),
  }
}

const rows = [
  row({
    id: 'space-b/-/chat/ops',
    spaceName: 'Black Mesa',
    name: 'Ops',
    unreadCount: 3,
    mentionCount: 1,
    lastMessage: {
      objectKey: 'chat/ops/message/2',
      content: { content: { case: 'text', value: 'Ping @alice' } },
    },
    lastActivityAt: new Date('2026-12-01T12:30:00Z'),
  }),
  row({ id: 'space-a/-/chat/general', unreadCount: 2 }),
  row({ id: 'space-a/-/chat/quiet', name: 'Quiet', topic: 'Low traffic' }),
]

describe('ChatRoomList', () => {
  it('draws an accessible list with unread and mention badges', () => {
    render(<ChatRoomList view={readyView(rows)} onSelect={vi.fn()} />)
    const nav = screen.getByRole('navigation', { name: 'Chat rooms' })
    const list = within(nav).getByRole('list', { name: 'Rooms' })
    const buttons = within(list).getAllByRole('button')
    expect(buttons.map((b) => b.getAttribute('aria-label'))).toEqual([
      'Ops in Black Mesa, 3 unread messages, 1 mention',
      'General in Aperture, 2 unread messages',
      'Quiet in Aperture',
    ])
    expect(
      within(buttons[0]).getByTestId('chat-room-mentions').textContent,
    ).toBe('1')
    expect(within(buttons[0]).getByTestId('chat-room-unread').textContent).toBe(
      '3',
    )
    expect(within(buttons[0]).getByText('Ping @alice')).toBeDefined()
    expect(buttons[0].querySelector('time')?.getAttribute('datetime')).toBe(
      '2026-12-01T12:30:00.000Z',
    )
    expect(within(buttons[2]).queryByTestId('chat-room-unread')).toBeNull()
    expect(within(buttons[2]).getByText('Low traffic')).toBeDefined()
    expect(screen.getByRole('status').textContent).toBe(
      '1 mention · 2 rooms unread',
    )
  })

  it('opens the room a reader clicks or taps', () => {
    const onSelect = vi.fn()
    render(<ChatRoomList view={readyView(rows)} onSelect={onSelect} />)
    fireEvent.click(
      screen.getByRole('button', { name: /^General in Aperture/ }),
    )
    expect(onSelect).toHaveBeenCalledWith(rows[1])
  })

  it('moves between rooms with the arrow keys', () => {
    render(<ChatRoomList view={readyView(rows)} onSelect={vi.fn()} />)
    const buttons = screen.getAllByRole('button')
    buttons[0].focus()
    fireEvent.keyDown(buttons[0], { key: 'ArrowDown' })
    expect(document.activeElement).toBe(buttons[1])
    fireEvent.keyDown(buttons[1], { key: 'End' })
    expect(document.activeElement).toBe(buttons[2])
    fireEvent.keyDown(buttons[2], { key: 'ArrowDown' })
    expect(document.activeElement).toBe(buttons[2])
    fireEvent.keyDown(buttons[2], { key: 'Home' })
    expect(document.activeElement).toBe(buttons[0])
    fireEvent.keyDown(buttons[0], { key: 'ArrowUp' })
    expect(document.activeElement).toBe(buttons[0])
  })

  it('marks the selected room as current', () => {
    render(
      <ChatRoomList
        view={readyView(rows)}
        selectedRoomId={rows[2].id}
        onSelect={vi.fn()}
      />,
    )
    expect(
      screen
        .getByRole('button', { name: 'Quiet in Aperture' })
        .getAttribute('aria-current'),
    ).toBe('page')
  })

  it('says all caught up when nothing is unread', () => {
    render(<ChatRoomList view={readyView([rows[2]])} onSelect={vi.fn()} />)
    expect(screen.getByRole('status').textContent).toBe('All caught up')
  })

  it('shows loading and empty states', () => {
    const { rerender } = render(
      <ChatRoomList
        view={{ ...readyView([]), status: 'loading' }}
        onSelect={vi.fn()}
      />,
    )
    expect(screen.getByText('Loading your rooms')).toBeDefined()
    rerender(
      <ChatRoomList
        view={{ ...readyView([]), status: 'empty' }}
        onSelect={vi.fn()}
      />,
    )
    expect(screen.getByText('No rooms yet')).toBeDefined()
    expect(screen.queryByRole('list')).toBeNull()
  })

  it('shows a failed Space with Retry beside the rooms that loaded', () => {
    const retry = vi.fn()
    render(
      <ChatRoomList
        view={{
          ...readyView([rows[1]]),
          failedSpaces: [
            {
              id: 'space-b',
              name: 'Black Mesa',
              status: 'failed',
              error: "Couldn't read the rooms in Black Mesa: offline",
              retry,
            },
          ],
        }}
        onSelect={vi.fn()}
      />,
    )
    expect(screen.getByRole('alert').textContent).toContain(
      "Couldn't read the rooms in Black Mesa: offline",
    )
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(retry).toHaveBeenCalled()
    expect(screen.getAllByRole('listitem')).toHaveLength(1)
  })

  it('explains a room that failed in its row', () => {
    render(
      <ChatRoomList
        view={readyView([
          row({
            id: 'x',
            status: 'failed',
            error: "Couldn't read this room: denied",
          }),
        ])}
        onSelect={vi.fn()}
      />,
    )
    expect(
      screen.getByRole('button', {
        name: "General in Aperture, couldn't load",
      }),
    ).toBeDefined()
    expect(screen.getByText("Couldn't read this room: denied")).toBeDefined()
  })
})

describe('room list copy', () => {
  it('caps badge counts and marks counts over unread history', () => {
    expect(badgeCount(5, true)).toBe('5')
    expect(badgeCount(5, false)).toBe('5+')
    expect(badgeCount(100, true)).toBe('99+')
  })

  it('moves focus only for navigation keys', () => {
    expect(nextRowIndex('ArrowDown', -1, 3)).toBe(0)
    expect(nextRowIndex('ArrowUp', -1, 3)).toBe(2)
    expect(nextRowIndex('a', 0, 3)).toBeNull()
    expect(nextRowIndex('ArrowDown', 0, 0)).toBeNull()
  })

  it('sums up the list', () => {
    expect(roomListSummary({ ...readyView([]), status: 'loading' })).toBe(
      'Loading rooms',
    )
    expect(roomListSummary({ ...readyView([]), status: 'empty' })).toBe(
      'No rooms',
    )
  })
})
