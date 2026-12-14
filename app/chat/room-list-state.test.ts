import { describe, expect, it } from 'vitest'

import type { ChatRoomSummary } from '@s4wave/sdk/chat/room-summary.js'

import {
  chatRoomId,
  chatRoomListReducer,
  chatRoomPath,
  initialChatRoomListState,
  selectChatRoomList,
  type ChatRoomListAction,
  type ChatRoomListState,
} from './room-list-state.js'

// summary builds a room summary with counts and a latest activity minute.
function summary(
  unreadCount: number,
  mentionCount = 0,
  minute: number | null = null,
): ChatRoomSummary {
  return {
    unreadCount,
    mentionCount,
    exact: true,
    lastMessage: null,
    lastActivityAt:
      minute === null ? null : new Date(Date.UTC(2026, 11, 1, 12, minute)),
  }
}

// reduce applies actions in order from the initial state.
function reduce(...actions: ChatRoomListAction[]): ChatRoomListState {
  return actions.reduce(chatRoomListReducer, initialChatRoomListState)
}

// twoSpaces lists two Spaces with their channels.
const twoSpaces: ChatRoomListAction[] = [
  {
    type: 'spaces',
    spaces: [
      { id: 'space-a', name: 'Aperture' },
      { id: 'space-b', name: 'Black Mesa' },
    ],
  },
  {
    type: 'space',
    spaceId: 'space-a',
    status: 'ready',
    channelKeys: ['chat/general', 'chat/ops'],
  },
  {
    type: 'space',
    spaceId: 'space-b',
    status: 'ready',
    channelKeys: ['chat/general'],
  },
]

// room reports a ready room with a summary.
function room(
  spaceId: string,
  channelKey: string,
  name: string,
  roomSummary: ChatRoomSummary,
): ChatRoomListAction {
  return {
    type: 'room',
    spaceId,
    channelKey,
    status: 'ready',
    name,
    summary: roomSummary,
  }
}

describe('chatRoomListReducer', () => {
  it('aggregates channels across Spaces with their Space names', () => {
    const view = selectChatRoomList(
      reduce(
        ...twoSpaces,
        room('space-a', 'chat/general', 'General', summary(0, 0, 1)),
        room('space-a', 'chat/ops', 'Ops', summary(0, 0, 2)),
        room('space-b', 'chat/general', 'General', summary(0, 0, 3)),
      ),
    )
    expect(view.status).toBe('ready')
    expect(view.rows.map((row) => [row.spaceName, row.name])).toEqual([
      ['Black Mesa', 'General'],
      ['Aperture', 'Ops'],
      ['Aperture', 'General'],
    ])
    expect(view.rows[0].id).toBe(chatRoomId('space-b', 'chat/general'))
  })

  it('sorts mentioned rooms, then unread rooms, then recent activity', () => {
    const view = selectChatRoomList(
      reduce(
        ...twoSpaces,
        room('space-a', 'chat/general', 'General', summary(0, 0, 50)),
        room('space-a', 'chat/ops', 'Ops', summary(3, 0, 10)),
        room('space-b', 'chat/general', 'General', summary(1, 1, 5)),
      ),
    )
    expect(view.rows.map((row) => row.id)).toEqual([
      'space-b/-/chat/general',
      'space-a/-/chat/ops',
      'space-a/-/chat/general',
    ])
    expect(view.unreadRooms).toBe(2)
    expect(view.mentionCount).toBe(1)
  })

  it('orders rooms with equal activity by Space and room name', () => {
    const view = selectChatRoomList(
      reduce(
        ...twoSpaces,
        room('space-b', 'chat/general', 'General', summary(0)),
        room('space-a', 'chat/ops', 'Ops', summary(0)),
        room('space-a', 'chat/general', 'General', summary(0)),
      ),
    )
    expect(view.rows.map((row) => row.id)).toEqual([
      'space-a/-/chat/general',
      'space-a/-/chat/ops',
      'space-b/-/chat/general',
    ])
  })

  it('keeps the last summary while a newer read loads', () => {
    const state = reduce(
      ...twoSpaces,
      room('space-a', 'chat/general', 'General', summary(2, 1)),
      {
        type: 'room',
        spaceId: 'space-a',
        channelKey: 'chat/general',
        status: 'loading',
      },
    )
    const [row] = selectChatRoomList(state).rows
    expect(row.status).toBe('loading')
    expect(row.unreadCount).toBe(2)
    expect(row.mentionCount).toBe(1)
    expect(row.name).toBe('General')
  })

  it('updates a room count live as new summaries arrive', () => {
    let state = reduce(
      ...twoSpaces,
      room('space-a', 'chat/general', 'General', summary(1)),
    )
    state = chatRoomListReducer(
      state,
      room('space-a', 'chat/general', 'General', summary(2)),
    )
    expect(selectChatRoomList(state).rows[0].unreadCount).toBe(2)
  })

  it('drops rooms whose channel or Space left, and late reports for them', () => {
    let state = reduce(
      ...twoSpaces,
      room('space-a', 'chat/general', 'General', summary(0)),
      room('space-a', 'chat/ops', 'Ops', summary(0)),
      room('space-b', 'chat/general', 'General', summary(0)),
    )
    state = chatRoomListReducer(state, {
      type: 'space',
      spaceId: 'space-a',
      status: 'ready',
      channelKeys: ['chat/general'],
    })
    state = chatRoomListReducer(state, {
      type: 'spaces',
      spaces: [{ id: 'space-a', name: 'Aperture' }],
    })
    state = chatRoomListReducer(
      state,
      room('space-a', 'chat/ops', 'Ops', summary(9)),
    )
    state = chatRoomListReducer(
      state,
      room('space-b', 'chat/general', 'General', summary(9)),
    )
    expect(selectChatRoomList(state).rows.map((row) => row.id)).toEqual([
      'space-a/-/chat/general',
    ])
  })

  it('reports loading until the Spaces are read, then empty', () => {
    expect(selectChatRoomList(initialChatRoomListState).status).toBe('loading')
    const listed = reduce({
      type: 'spaces',
      spaces: [{ id: 'space-a', name: 'Aperture' }],
    })
    expect(selectChatRoomList(listed).status).toBe('loading')
    const read = chatRoomListReducer(listed, {
      type: 'space',
      spaceId: 'space-a',
      status: 'ready',
      channelKeys: [],
    })
    expect(selectChatRoomList(read).status).toBe('empty')
    expect(
      selectChatRoomList(reduce({ type: 'spaces', spaces: [] })).status,
    ).toBe('empty')
  })

  it('lists a failed Space with its error and retry', () => {
    const retry = () => {}
    const state = reduce(
      ...twoSpaces,
      {
        type: 'space',
        spaceId: 'space-b',
        status: 'failed',
        error: new Error('offline'),
        retry,
      },
      room('space-a', 'chat/general', 'General', summary(0)),
    )
    const view = selectChatRoomList(state)
    expect(view.failedSpaces).toHaveLength(1)
    expect(view.failedSpaces[0].error).toBe(
      "Couldn't read the rooms in Black Mesa: offline",
    )
    expect(view.failedSpaces[0].retry).toBe(retry)
    expect(view.status).toBe('ready')
  })

  it('marks a failed room with its error', () => {
    const [row] = selectChatRoomList(
      reduce(...twoSpaces, {
        type: 'room',
        spaceId: 'space-a',
        channelKey: 'chat/general',
        status: 'failed',
        error: new Error('denied'),
      }),
    ).rows
    expect(row.status).toBe('failed')
    expect(row.error).toBe("Couldn't read this room: denied")
    expect(row.name).toBe('Channel')
  })
})

describe('chatRoomPath', () => {
  it('opens the channel in its Space', () => {
    expect(chatRoomPath({ spaceId: 's1', channelKey: 'chat/general' })).toBe(
      'so/s1/-/chat/general',
    )
    expect(
      chatRoomPath({ spaceId: 's1', channelKey: 'chat/general', orgId: 'o1' }),
    ).toBe('org/o1/so/s1/-/chat/general')
  })
})
