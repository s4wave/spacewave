import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import type {
  ChatMessageInfo,
  GetChannelInfoResponse,
  ListMessagesResponse,
  WatchReadPositionsResponse,
} from '@s4wave/sdk/chat/rpc/rpc.pb.js'

import { ChatRoomListSources } from './ChatRoomListPage.js'
import { chatRoomSpaces } from './room-list-state.js'

// ready wraps a value as a settled resource.
function ready<T>(value: T) {
  return { value, loading: false, error: null, retry: vi.fn() }
}

// failedSpaces names the Spaces whose mount fails.
const failedSpaces = new Set<string>()
const spaceRetry = vi.fn()

// spaceMounts holds one stable mount resource per Space, so each Space's
// World query can tell which Space it reads.
const spaceMounts = new Map<string, unknown>()
function spaceMount(spaceId: string) {
  let mount = spaceMounts.get(spaceId)
  if (!mount) {
    mount = failedSpaces.has(spaceId)
      ? {
          value: null,
          loading: false,
          error: new Error('offline'),
          retry: spaceRetry,
        }
      : ready({ spaceId })
    spaceMounts.set(spaceId, mount)
  }
  return mount
}

vi.mock('@s4wave/app/hooks/useSharedMounts.js', () => ({
  useSharedObjectMount: (_session: unknown, spaceId: string) =>
    spaceMount(spaceId),
  useSharedObjectBodyMount: (parent: unknown) => parent,
  useSpaceMount: (parent: unknown) => parent,
  useSpaceWorldMount: (parent: unknown) => parent,
}))

// spaceChannels lists each Space's channel keys, as its World query reports.
const spaceChannels = new Map<string, ReturnType<typeof ready>>()
const noChannels = ready([])
vi.mock('@s4wave/web/hooks/useWorldQuery.js', () => ({
  useWorldQuery: (world: { value: { spaceId: string } | null }) =>
    (world.value && spaceChannels.get(world.value.spaceId)) ?? noChannels,
}))

// FakeChannel serves one channel's streams and history pages.
class FakeChannel {
  history: ChatMessageInfo[] = []
  info: GetChannelInfoResponse
  receipts: WatchReadPositionsResponse
  private listeners = new Set<() => void>()

  constructor(name: string, receipts: WatchReadPositionsResponse) {
    this.info = { name, messageCount: 0n }
    this.receipts = receipts
  }

  // append adds a message and streams the new message count.
  append(message: Omit<ChatMessageInfo, 'index'>) {
    this.history = [
      ...this.history,
      { ...message, index: BigInt(this.history.length) },
    ]
    this.info = { ...this.info, messageCount: BigInt(this.history.length) }
    this.notify()
  }

  // read moves the person's read position and streams the receipts.
  read(nextIndex: bigint) {
    const personId = this.receipts.personId ?? ''
    this.receipts = {
      ...this.receipts,
      positions: { ...this.receipts.positions, [personId]: { nextIndex } },
    }
    this.notify()
  }

  watchChannelInfo(signal?: AbortSignal) {
    return this.follow(() => this.info, signal)
  }

  watchReadPositions(signal?: AbortSignal) {
    return this.follow(() => this.receipts, signal)
  }

  listMessages(_beforeKey?: string, limit = 50) {
    return Promise.resolve(this.page(this.history.length, limit))
  }

  listMessagesBefore(beforeIndex: bigint, limit = 50) {
    return Promise.resolve(this.page(Number(beforeIndex), limit))
  }

  private page(end: number, limit: number): ListMessagesResponse {
    const start = Math.max(0, end - limit)
    return { messages: this.history.slice(start, end), hasMore: start > 0 }
  }

  private notify() {
    for (const listener of Array.from(this.listeners)) listener()
  }

  // follow yields the current value, then again after each change, until
  // the signal aborts: a server stream, not a poll.
  private async *follow<T>(current: () => T, signal?: AbortSignal) {
    let sent: T | null = null
    while (!signal?.aborted) {
      const value = current()
      if (value !== sent) {
        sent = value
        yield value
      }
      await new Promise<void>((resolve) => {
        const wake = () => {
          this.listeners.delete(wake)
          resolve()
        }
        this.listeners.add(wake)
        signal?.addEventListener('abort', wake, { once: true })
      })
    }
  }
}

// channelHandles holds a stable handle resource per channel key.
const channelHandles = new Map<string, ReturnType<typeof ready>>()
const noHandle = ready(null)
vi.mock('@s4wave/web/hooks/useAccessTypedHandle.js', () => ({
  useAccessTypedHandle: (_world: unknown, channelKey: string) =>
    channelHandles.get(channelKey) ?? noHandle,
}))

// addChannel registers a channel for a key of a Space.
function addChannel(key: string, channel: FakeChannel) {
  channelHandles.set(key, ready(channel))
}

// text is a plain text message from a person.
function text(personId: string, body: string): Omit<ChatMessageInfo, 'index'> {
  return {
    objectKey: `message/${body}`,
    personId,
    content: { content: { case: 'text', value: body } },
    createdAt: new Date('2026-12-01T12:00:00Z'),
  }
}

// mention is a Matrix message event mentioning user IDs.
function mention(
  personId: string,
  userIds: string[],
): Omit<ChatMessageInfo, 'index'> {
  return {
    objectKey: `message/mention-${userIds.join()}`,
    personId,
    content: {
      content: {
        case: 'event',
        value: {
          type: 'm.room.message',
          contentJson: JSON.stringify({
            body: 'ping',
            'm.mentions': { user_ids: userIds },
          }),
        },
      },
    },
    createdAt: new Date('2026-12-01T12:05:00Z'),
  }
}

afterEach(() => {
  cleanup()
  failedSpaces.clear()
  spaceMounts.clear()
  spaceChannels.clear()
  channelHandles.clear()
  spaceRetry.mockClear()
})

const session = ready({}) as never
const spaces = [
  { id: 'space-a', name: 'Aperture' },
  { id: 'space-b', name: 'Black Mesa' },
]

// roomButton finds a room's row by its accessible name prefix.
function roomButton(prefix: string) {
  return screen.getByRole('button', { name: new RegExp(`^${prefix}`) })
}

describe('ChatRoomListSources', () => {
  it('lists rooms across Spaces with live unread and mention counts', async () => {
    // Space A holds General, read up to one of three messages, and Ops.
    const general = new FakeChannel('General', {
      personId: 'alice',
      positions: { alice: { nextIndex: 1n } },
    })
    general.append(text('bob', 'one'))
    general.append(text('bob', 'two'))
    general.append(text('bob', 'three'))
    const ops = new FakeChannel('Ops', { personId: 'alice', positions: {} })
    ops.append(mention('bob', ['@alice:hs']))
    ops.append(mention('bob', ['@carol:hs']))
    // Space B holds Lab, all read.
    const lab = new FakeChannel('Lab', {
      personId: 'alice',
      positions: { alice: { nextIndex: 1n } },
    })
    lab.append(text('bob', 'done'))
    addChannel('chat/general', general)
    addChannel('chat/ops', ops)
    addChannel('chat/lab', lab)
    spaceChannels.set('space-a', ready(['chat/general', 'chat/ops']))
    spaceChannels.set('space-b', ready(['chat/lab']))

    const onSelect = vi.fn()
    render(
      <ChatRoomListSources
        session={session}
        spaces={spaces}
        onSelect={onSelect}
      />,
    )

    // Mentioned first, then unread, then read.
    await waitFor(() => {
      expect(
        screen.getAllByRole('button').map((b) => b.getAttribute('aria-label')),
      ).toEqual([
        'Ops in Aperture, 2 unread messages, 1 mention',
        'General in Aperture, 2 unread messages',
        'Lab in Black Mesa',
      ])
    })
    expect(screen.getByRole('status').textContent).toBe(
      '1 mention · 2 rooms unread',
    )

    // A new message in General raises its count without a reload.
    act(() => general.append(text('bob', 'four')))
    await waitFor(() => {
      expect(roomButton('General').getAttribute('aria-label')).toBe(
        'General in Aperture, 3 unread messages',
      )
    })

    // A message mentioning Alice in Lab moves it above General.
    act(() => lab.append(mention('bob', ['@alice:hs'])))
    await waitFor(() => {
      expect(screen.getAllByRole('button')[1].getAttribute('aria-label')).toBe(
        'Lab in Black Mesa, 1 unread message, 1 mention',
      )
    })

    // Reading General to the end clears its count.
    act(() => general.read(4n))
    await waitFor(() => {
      expect(roomButton('General').getAttribute('aria-label')).toBe(
        'General in Aperture',
      )
    })

    // Selecting a room reports its Space and channel.
    fireEvent.click(roomButton('Ops'))
    expect(onSelect).toHaveBeenCalledWith(
      expect.objectContaining({ spaceId: 'space-a', channelKey: 'chat/ops' }),
    )
  })

  it('keeps the rooms that loaded when a Space fails to open', async () => {
    const general = new FakeChannel('General', {
      personId: 'alice',
      positions: {},
    })
    addChannel('chat/general', general)
    spaceChannels.set('space-a', ready(['chat/general']))
    failedSpaces.add('space-b')

    render(
      <ChatRoomListSources
        session={session}
        spaces={spaces}
        onSelect={vi.fn()}
      />,
    )

    await waitFor(() => {
      expect(screen.getByRole('alert').textContent).toContain(
        "Couldn't read the rooms in Black Mesa: offline",
      )
    })
    await waitFor(() => {
      expect(
        within(roomButton('General')).getByText('No messages yet'),
      ).toBeDefined()
    })
    expect(roomButton('General').getAttribute('aria-label')).toBe(
      'General in Aperture',
    )
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(spaceRetry).toHaveBeenCalled()
  })

  it('shows loading until the Space list arrives, then empty', async () => {
    const { rerender } = render(
      <ChatRoomListSources
        session={session}
        spaces={null}
        onSelect={vi.fn()}
      />,
    )
    expect(screen.getByText('Loading your rooms')).toBeDefined()
    rerender(
      <ChatRoomListSources session={session} spaces={[]} onSelect={vi.fn()} />,
    )
    await waitFor(() => {
      expect(screen.getByText('No rooms yet')).toBeDefined()
    })
  })
})

describe('chatRoomSpaces', () => {
  it('names listed Spaces and skips entries without an ID', () => {
    expect(chatRoomSpaces(null)).toBeNull()
    expect(
      chatRoomSpaces([
        {
          entry: { ref: { providerResourceRef: { id: 's1' } } },
          spaceMeta: { name: 'Aperture' },
        },
        { entry: { ref: { providerResourceRef: { id: 's2' } } } },
        { spaceMeta: { name: 'No ID' } },
      ]),
    ).toEqual([
      { id: 's1', name: 'Aperture' },
      { id: 's2', name: 'Untitled' },
    ])
  })
})
