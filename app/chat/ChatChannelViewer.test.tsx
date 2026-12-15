import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import type {
  ChatMessageInfo,
  WatchReadPositionsResponse,
} from '@s4wave/sdk/chat/rpc/rpc.pb.js'
import {
  messageMentionsPerson,
  messageTimeline,
  parseMentions,
} from '@s4wave/sdk/chat/room-summary.js'
import { buildTextEvent } from '@s4wave/sdk/chat/text-event.js'
import { SOParticipantRole } from '@s4wave/core/sobject/sobject.pb.js'

import { ChatChannelViewer } from './ChatChannelViewer.js'

// StreamName names the channel watch a mocked stream answers.
type StreamName = 'messages' | 'info' | 'receipts'

// StreamState is what the mocked useStreamingResource returns for one watch.
interface StreamState {
  value: unknown
  loading: boolean
  error: Error | null
  retry: () => void
}

const mocks = vi.hoisted(() => {
  const chat = {
    sendMessage: vi.fn(),
    sendContent: vi.fn(),
    updateReadPosition: vi.fn(),
    updateModerators: vi.fn(),
  }
  return {
    chat,
    sharing: null as unknown,
    handle: { value: chat, loading: false, error: null, retry: () => {} },
    streams: {} as Record<StreamName, StreamState>,
  }
})

vi.mock('@s4wave/web/contexts/space-container-context.js', () => ({
  SpaceContainerContext: {
    useContextSafe: () =>
      mocks.sharing ? { spaceSharingState: mocks.sharing } : null,
  },
}))

vi.mock('@s4wave/web/hooks/useAccessTypedHandle.js', () => ({
  useAccessTypedHandle: () => mocks.handle,
}))

// useStreamingResource answers each watch by the ChatHandle method its
// callback calls.
vi.mock('@aptre/bldr-sdk/hooks/useStreamingResource.js', () => ({
  useStreamingResource: (
    _handle: unknown,
    fn: (chat: unknown, signal: AbortSignal) => StreamName,
  ) =>
    mocks.streams[
      fn(
        {
          watchMessages: () => 'messages',
          watchChannelInfo: () => 'info',
          watchReadPositions: () => 'receipts',
        },
        new AbortController().signal,
      )
    ],
}))

const retry = vi.fn()

// ready wraps a loaded stream value.
function ready(value: unknown): StreamState {
  return { value, loading: false, error: null, retry }
}

// setStreams loads a history and alice's read position report.
function setStreams(
  history: ChatMessageInfo[] | null,
  receipts: WatchReadPositionsResponse = { personId: 'alice', positions: {} },
  error: Error | null = null,
) {
  mocks.streams = {
    messages: { value: history, loading: false, error, retry },
    info: ready({ name: 'general', topic: '' }),
    receipts: ready(receipts),
  }
}

const rootKey = 'chat/general/message/0'

// history is a channel where bob answered alice's question in a thread.
const history: ChatMessageInfo[] = [
  {
    objectKey: rootKey,
    index: 0n,
    personId: 'alice',
    senderPeerId: 'peer-alice',
    text: 'Who ships tonight?',
    createdAt: new Date(),
  },
  {
    objectKey: 'chat/general/message/1',
    index: 1n,
    personId: 'bob',
    senderPeerId: 'peer-bob',
    content: buildTextEvent({
      body: 'I can take it',
      thread: { rootKey, fallbackReplyKey: rootKey },
    }),
    createdAt: new Date(),
  },
  {
    objectKey: 'chat/general/message/2',
    index: 2n,
    personId: 'carol',
    senderPeerId: 'peer-carol',
    text: 'Lunch first',
    createdAt: new Date(),
  },
]

const objectInfo = {
  info: {
    case: 'worldObjectInfo' as const,
    value: { objectKey: 'chat/general', objectType: 'spacewave-chat/channel' },
  },
}

const worldState = { value: null, loading: false, error: null, retry: vi.fn() }

// renderChannel draws the viewer on the general channel.
function renderChannel() {
  return render(
    <ChatChannelViewer
      objectInfo={objectInfo}
      worldState={worldState as never}
    />,
  )
}

// readCalls lists the read position advances the viewer sent.
function readCalls() {
  return mocks.chat.updateReadPosition.mock.calls.map(([index, root]) => [
    index,
    root,
  ])
}

// sentEvent returns the event content the last sendContent call carried.
function sentEvent() {
  const content = mocks.chat.sendContent.mock.lastCall?.[0]
  if (content?.content?.case !== 'event') throw new Error('expected an event')
  return { content, event: content.content.value }
}

afterEach(() => {
  cleanup()
  retry.mockClear()
  mocks.chat.sendMessage.mockReset()
  mocks.chat.sendContent.mockReset()
  mocks.chat.updateReadPosition.mockReset()
  mocks.chat.updateModerators.mockReset()
  mocks.sharing = null
})

describe('ChatChannelViewer', () => {
  it('settles an empty initial snapshot', () => {
    setStreams([])
    renderChannel()
    expect(screen.getByText('Start the conversation')).toBeDefined()
    expect(screen.queryByText('Loading the messages')).toBeNull()
  })

  it('does not carry a populated channel into a newly selected empty channel', async () => {
    // Show a channel with one message.
    setStreams([
      {
        objectKey: 'chat/a/message/0',
        senderPeerId: 'peer-a',
        text: 'channel A message',
        createdAt: new Date(),
      },
    ])
    const { rerender } = renderChannel()
    expect(await screen.findByText('channel A message')).toBeDefined()

    // Select an empty channel.
    setStreams([])
    rerender(
      <ChatChannelViewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: {
              objectKey: 'chat/empty',
              objectType: 'spacewave-chat/channel',
            },
          },
        }}
        worldState={worldState as never}
      />,
    )
    await waitFor(() =>
      expect(screen.queryByText('channel A message')).toBeNull(),
    )
    expect(screen.getByText('Start the conversation')).toBeDefined()
  })

  it('offers retry when channel history fails', () => {
    setStreams(null, undefined, new Error('offline'))
    renderChannel()
    expect(
      screen.getByText("Couldn't load the messages: offline"),
    ).toBeDefined()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(retry).toHaveBeenCalled()
  })

  it('names the channel instead of showing its object key', () => {
    setStreams([])
    mocks.streams.info = ready(null)
    renderChannel()
    expect(screen.getByText('Channel')).toBeDefined()
    expect(screen.queryByText('chat/general')).toBeNull()
  })
})

describe('ChatChannelViewer threads', () => {
  it('opens a thread from its summary and closes it again', async () => {
    // Show the channel; the reply sits behind its root's summary.
    setStreams(history)
    renderChannel()
    expect(screen.queryByText('I can take it')).toBeNull()

    // The summary opens the thread with the root above its reply.
    fireEvent.click(
      screen.getByRole('button', { name: /^Open thread, 1 reply/ }),
    )
    const thread = await screen.findByRole('complementary', { name: 'Thread' })
    expect(thread.textContent).toContain('Who ships tonight?')
    expect(screen.getByText('I can take it')).toBeDefined()
    expect(screen.getByLabelText('Thread messages')).toBeDefined()

    // Back returns to the channel.
    fireEvent.click(screen.getByRole('button', { name: 'Back to channel' }))
    expect(screen.queryByRole('complementary', { name: 'Thread' })).toBeNull()

    // Reply in thread opens an empty thread, and Escape closes it.
    fireEvent.click(screen.getByRole('button', { name: 'Reply in thread' }))
    expect(screen.getByText(/^No replies yet · Lunch first/)).toBeDefined()
    fireEvent.keyDown(screen.getByRole('textbox', { name: 'Reply' }), {
      key: 'Escape',
    })
    expect(screen.queryByRole('complementary', { name: 'Thread' })).toBeNull()
  })

  it('sends a reply that attaches to the thread root', async () => {
    // Open bob's thread and reply.
    setStreams(history)
    mocks.chat.sendContent.mockResolvedValue({})
    renderChannel()
    fireEvent.click(screen.getByRole('button', { name: /^Open thread/ }))
    const reply = screen.getByRole('textbox', { name: 'Reply' })
    fireEvent.change(reply, { target: { value: 'Thanks bob' } })
    fireEvent.keyDown(reply, { key: 'Enter' })

    // The reply names the root as its thread and answers the last reply.
    await waitFor(() => expect(mocks.chat.sendContent).toHaveBeenCalledTimes(1))
    const { content, event } = sentEvent()
    expect(event.relation).toEqual({
      type: 'm.thread',
      targetKey: rootKey,
      replyToKey: 'chat/general/message/1',
      isFallingBack: true,
    })
    expect(JSON.parse(event.contentJson ?? '').body).toBe('Thanks bob')
    expect(messageTimeline({ content })).toBe(rootKey)
    expect(mocks.chat.sendMessage).not.toHaveBeenCalled()
    await waitFor(() => expect(reply).toHaveProperty('value', ''))
  })

  it('shows a reply the watch delivers in the open thread', () => {
    // Open the thread, then deliver carol's reply through the watch.
    setStreams(history)
    const { rerender } = renderChannel()
    fireEvent.click(screen.getByRole('button', { name: /^Open thread/ }))
    setStreams([
      ...history,
      {
        objectKey: 'chat/general/message/3',
        index: 3n,
        personId: 'carol',
        senderPeerId: 'peer-carol',
        content: buildTextEvent({
          body: 'Count me in',
          thread: { rootKey, fallbackReplyKey: 'chat/general/message/1' },
        }),
        createdAt: new Date(),
      },
    ])
    rerender(
      <ChatChannelViewer
        objectInfo={objectInfo}
        worldState={worldState as never}
      />,
    )

    // The thread shows it and the summary counts it.
    expect(screen.getByText('Count me in')).toBeDefined()
    expect(screen.getByText(/^2 replies · Who ships tonight\?/)).toBeDefined()
    expect(
      screen.getByRole('button', { name: /^Open thread, 2 replies/ }),
    ).toBeDefined()
  })
})

describe('ChatChannelViewer mentions', () => {
  it('sends picked mentions that the room list reads back', async () => {
    // Mention bob from the menu, then send.
    setStreams(history)
    mocks.chat.sendContent.mockResolvedValue({})
    renderChannel()
    const input = screen.getByRole('textbox', { name: 'Message' })
    fireEvent.change(input, { target: { value: '@b', selectionStart: 2 } })
    const menu = screen.getByRole('listbox', { name: 'Mention someone' })
    expect(menu.textContent).toContain('bob')
    expect(menu.textContent).not.toContain('alice')
    fireEvent.keyDown(input, { key: 'Enter' })
    expect(mocks.chat.sendContent).not.toHaveBeenCalled()
    fireEvent.change(input, {
      target: { value: '@bob ship it', selectionStart: 12 },
    })
    fireEvent.keyDown(input, { key: 'Enter' })

    // The message carries m.mentions that bob's badge counts.
    await waitFor(() => expect(mocks.chat.sendContent).toHaveBeenCalledTimes(1))
    const { content, event } = sentEvent()
    expect(parseMentions(event.contentJson)).toEqual({
      userIds: ['bob'],
      room: false,
    })
    expect(event.relation).toBeUndefined()
    const delivered = { objectKey: 'chat/general/message/9', content }
    expect(messageMentionsPerson(delivered, 'bob')).toBe(true)
    expect(messageMentionsPerson(delivered, 'carol')).toBe(false)
  })

  it('sends a message without mentions as plain text', async () => {
    setStreams(history)
    mocks.chat.sendMessage.mockResolvedValue({})
    renderChannel()
    const input = screen.getByRole('textbox', { name: 'Message' })
    fireEvent.change(input, { target: { value: 'hello all' } })
    fireEvent.keyDown(input, { key: 'Enter' })
    await waitFor(() =>
      expect(mocks.chat.sendMessage).toHaveBeenCalledWith('hello all'),
    )
    expect(mocks.chat.sendContent).not.toHaveBeenCalled()
  })
})

describe('ChatChannelViewer read positions', () => {
  it('advances once per newest message while the channel shows', async () => {
    // Viewing the channel marks its whole history read once.
    setStreams(history)
    mocks.chat.updateReadPosition.mockResolvedValue({})
    const { rerender } = renderChannel()
    await waitFor(() => expect(readCalls()).toEqual([[3n, undefined]]))

    // Re-rendering the same history sends nothing more.
    const redraw = () =>
      rerender(
        <ChatChannelViewer
          objectInfo={objectInfo}
          worldState={worldState as never}
        />,
      )
    setStreams([...history])
    redraw()

    // The watch confirming the position sends nothing more either.
    setStreams([...history], {
      personId: 'alice',
      positions: { alice: { nextIndex: 3n } },
    })
    redraw()

    // A new message the reader sees advances past it once.
    const arrived: ChatMessageInfo = {
      objectKey: 'chat/general/message/3',
      index: 3n,
      personId: 'bob',
      senderPeerId: 'peer-bob',
      text: 'Done',
      createdAt: new Date(),
    }
    setStreams([...history, arrived], {
      personId: 'alice',
      positions: { alice: { nextIndex: 3n } },
    })
    redraw()
    await waitFor(() =>
      expect(readCalls()).toEqual([
        [3n, undefined],
        [4n, undefined],
      ]),
    )
    setStreams([...history, arrived], {
      personId: 'alice',
      positions: { alice: { nextIndex: 4n } },
    })
    redraw()
    await new Promise((resolve) => queueMicrotask(() => resolve(null)))
    expect(mocks.chat.updateReadPosition).toHaveBeenCalledTimes(2)
  })

  it('sends nothing the watch already reports', async () => {
    setStreams(history, {
      personId: 'alice',
      positions: { alice: { nextIndex: 3n } },
    })
    renderChannel()
    expect(await screen.findByText('Lunch first')).toBeDefined()
    expect(mocks.chat.updateReadPosition).not.toHaveBeenCalled()
  })

  it('sends nothing for a reader without a person', async () => {
    setStreams(history, { positions: {} })
    renderChannel()
    expect(await screen.findByText('Lunch first')).toBeDefined()
    expect(mocks.chat.updateReadPosition).not.toHaveBeenCalled()
  })

  it('advances the open thread over its replies', async () => {
    // View the channel, and let the watch confirm its position.
    setStreams(history)
    mocks.chat.updateReadPosition.mockResolvedValue({})
    const { rerender } = renderChannel()
    await waitFor(() => expect(readCalls()).toEqual([[3n, undefined]]))
    const confirmed = {
      personId: 'alice',
      positions: { alice: { nextIndex: 3n } },
    }
    const redraw = () =>
      rerender(
        <ChatChannelViewer
          objectInfo={objectInfo}
          worldState={worldState as never}
        />,
      )
    setStreams(history, confirmed)
    redraw()

    // Opening the thread asks nothing, since the channel covers its reply.
    fireEvent.click(screen.getByRole('button', { name: /^Open thread/ }))
    await new Promise((resolve) => queueMicrotask(() => resolve(null)))
    expect(readCalls()).toEqual([[3n, undefined]])

    // A reply arriving in the open thread advances that thread once.
    setStreams(
      [
        ...history,
        {
          objectKey: 'chat/general/message/3',
          index: 3n,
          personId: 'carol',
          senderPeerId: 'peer-carol',
          content: buildTextEvent({
            body: 'Count me in',
            thread: { rootKey, fallbackReplyKey: 'chat/general/message/1' },
          }),
          createdAt: new Date(),
        },
      ],
      confirmed,
    )
    redraw()
    await waitFor(() =>
      expect(readCalls()).toEqual([
        [3n, undefined],
        [4n, rootKey],
      ]),
    )
    redraw()
    expect(mocks.chat.updateReadPosition).toHaveBeenCalledTimes(2)
  })
})

describe('ChatChannelViewer moderators', () => {
  // openModerators loads a channel listing dave and opens its panel.
  function openModerators() {
    setStreams(history)
    mocks.streams.info = ready({ name: 'general', moderators: ['dave'] })
    renderChannel()
    fireEvent.click(screen.getByRole('button', { name: 'Moderators' }))
    return screen.getByRole('complementary', { name: 'Moderators' })
  }

  it('shows a reader who is not an owner the list without changes', () => {
    const panel = openModerators()
    expect(panel.textContent).toContain('dave')
    expect(panel.textContent).toContain(
      'Only a Space owner can change this list.',
    )
    expect(screen.queryByRole('button', { name: /^(Add|Remove)/ })).toBeNull()
    expect(screen.queryByLabelText('Person ID')).toBeNull()
  })

  it('lets an owner add a participant and remove a moderator', async () => {
    // An owner sees participants and writers who are not listed.
    mocks.sharing = {
      viewerRole: SOParticipantRole.SOParticipantRole_OWNER,
      participants: [
        { peerId: 'peer-erin', entityId: 'erin' },
        { peerId: 'peer-dave', entityId: 'dave' },
      ],
    }
    mocks.chat.updateModerators.mockResolvedValue({ moderators: [] })
    openModerators()
    expect(screen.queryByRole('button', { name: 'Add dave' })).toBeNull()

    // Adding erin sends one change for erin.
    fireEvent.click(screen.getByRole('button', { name: 'Add erin' }))
    await waitFor(() =>
      expect(mocks.chat.updateModerators).toHaveBeenCalledWith(['erin'], []),
    )

    // Removing dave sends one change for dave.
    await waitFor(() =>
      expect(
        screen
          .getByRole('button', { name: 'Remove dave' })
          .hasAttribute('disabled'),
      ).toBe(false),
    )
    fireEvent.click(screen.getByRole('button', { name: 'Remove dave' }))
    await waitFor(() =>
      expect(mocks.chat.updateModerators).toHaveBeenLastCalledWith(
        [],
        ['dave'],
      ),
    )
  })

  it('closes the open thread when the moderators panel opens', () => {
    setStreams(history)
    renderChannel()
    fireEvent.click(
      screen.getByRole('button', { name: /^Open thread, 1 reply/ }),
    )
    expect(screen.getByRole('complementary', { name: 'Thread' })).toBeDefined()
    fireEvent.click(screen.getByRole('button', { name: 'Moderators' }))
    expect(screen.queryByRole('complementary', { name: 'Thread' })).toBeNull()
    expect(
      screen.getByRole('complementary', { name: 'Moderators' }),
    ).toBeDefined()
  })
})
