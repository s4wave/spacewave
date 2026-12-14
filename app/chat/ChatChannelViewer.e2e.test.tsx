import { afterEach, describe, expect, it, vi } from 'vitest'
import { page, userEvent } from 'vitest/browser'
import { cleanup, render } from 'vitest-browser-react'

import '@s4wave/web/style/app.css'

import type {
  ChatMessageInfo,
  WatchReadPositionsResponse,
} from '@s4wave/sdk/chat/rpc/rpc.pb.js'
import type { ChatMessageContent } from '@s4wave/sdk/chat/content/content.pb.js'
import {
  messageTimeline,
  parseMentions,
} from '@s4wave/sdk/chat/room-summary.js'
import { buildTextEvent } from '@s4wave/sdk/chat/text-event.js'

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
  }
  return {
    chat,
    handle: { value: chat, loading: false, error: null, retry: () => {} },
    streams: {} as Record<StreamName, StreamState>,
  }
})

vi.mock('@s4wave/web/hooks/useAccessTypedHandle.js', () => ({
  useAccessTypedHandle: () => mocks.handle,
}))

// useStreamingResource answers each watch by the ChatHandle method its
// callback calls, so the history, the name and the read positions read
// separately.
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

// ready wraps a loaded stream value.
function ready(value: unknown): StreamState {
  return { value, loading: false, error: null, retry: vi.fn() }
}

// noReceipts is a read position report for a reader with no position yet.
const noReceipts: WatchReadPositionsResponse = {
  personId: 'alice',
  positions: {},
}

const longPeer = '12D3KooWQYhTNQdmr3ArTeUHRYzFg94BKyTkoWBDWez9kSCVe2Xo'
const longUrl =
  'https://example.com/a/very/long/link/without/any/break/points/' +
  'x'.repeat(120)

// history is a channel with long peer IDs, an agent author, a reply, a
// removed message and an unbroken link, every row a phone pane must wrap.
const history = [
  {
    objectKey: 'chat/general/message/0',
    senderPeerId: longPeer,
    text: 'Morning! Has anyone looked at the release notes for this week?',
    createdAt: new Date(Date.now() - 86_400_000 * 3),
    replyToKey: '',
  },
  {
    objectKey: 'chat/general/message/1',
    senderPeerId: longPeer,
    text: longUrl,
    createdAt: new Date(Date.now() - 86_400_000 * 3),
    replyToKey: '',
  },
  {
    objectKey: 'chat/general/message/2',
    senderPeerId: '12D3KooWBob9xS1kqJ5nYQd8vWc4M7gUo2Tz6Lp3HfRaE1sXyZ',
    author: 'release-notes-assistant-with-a-long-name',
    text: 'I drafted them,\nsee the link above.',
    createdAt: new Date(),
    replyToKey: 'chat/general/message/0',
  },
  {
    objectKey: 'chat/general/message/3',
    senderPeerId: longPeer,
    text: '',
    redactedByKey: 'chat/general/message/9',
    createdAt: new Date(),
    replyToKey: '',
  },
]

const objectInfo = {
  info: {
    case: 'worldObjectInfo' as const,
    value: {
      objectKey: 'chat/general',
      objectType: 'spacewave-chat/channel',
    },
  },
}

// expectNoOverflow checks that nothing inside root passes its right edge and
// that no element scrolls sideways. A truncation that clips its text on
// purpose, with an ellipsis or hidden overflow, is not a scroll.
function expectNoOverflow(root: HTMLElement) {
  const edge = root.getBoundingClientRect().right
  const over = [...root.querySelectorAll<HTMLElement>('*')]
    .filter((el) => el.getBoundingClientRect().right > edge + 1)
    .map((el) => `<${el.tagName}> ${(el.textContent ?? '').slice(0, 40)}`)
  expect(over).toEqual([])
  const sideways = [...root.querySelectorAll<HTMLElement>('*')]
    .filter((el) => {
      const style = getComputedStyle(el)
      const clipped =
        style.textOverflow === 'ellipsis' ||
        style.overflowX === 'hidden' ||
        style.overflowX === 'clip'
      return !clipped && el.scrollWidth - el.clientWidth > 1
    })
    .map(
      (el) =>
        `<${el.tagName} class="${el.className}"> ${el.scrollWidth}/${el.clientWidth}`,
    )
  expect(sideways).toEqual([])
}

// channelElement is the channel viewer in a pane of the given size.
function channelElement(width: number, height: number) {
  return (
    <div
      className="viewer-pane bg-background-primary h-(--pane-height) w-(--pane-width)"
      style={
        {
          '--pane-width': `${width}px`,
          '--pane-height': `${height}px`,
        } as React.CSSProperties
      }
    >
      <ChatChannelViewer
        objectInfo={objectInfo}
        worldState={{ value: null } as never}
      />
    </div>
  )
}

// renderChannel draws the channel viewer in a pane filling a viewport of
// the given size, and redraws it after a mocked watch reports again.
async function renderChannel(width = 360, height = 640) {
  await page.viewport(width, height)
  const screen = await render(channelElement(width, height))
  return {
    root: screen.container.firstElementChild as HTMLElement,
    rerender: () => screen.rerender(channelElement(width, height)),
  }
}

// resetChat clears the recorded calls and answers every channel call.
function resetChat() {
  mocks.chat.sendMessage.mockReset().mockResolvedValue({})
  mocks.chat.sendContent.mockReset().mockResolvedValue({})
  mocks.chat.updateReadPosition.mockReset().mockResolvedValue({})
}
resetChat()

describe('Chat channel at 360px', () => {
  afterEach(async () => {
    await cleanup()
    resetChat()
  })

  it('wraps the bar, messages and a failed send without overflow', async () => {
    // Show a channel with a long name and topic, and a send that fails.
    mocks.streams = {
      messages: { value: history, loading: false, error: null, retry: vi.fn() },
      info: {
        value: {
          name: 'Release planning and coordination for the whole team',
          topic: 'Weekly release notes, blockers and who ships what',
        },
        loading: false,
        error: null,
        retry: vi.fn(),
      },
      receipts: ready(noReceipts),
    }
    mocks.chat.sendMessage.mockRejectedValueOnce(
      new Error('no peer in this space is reachable right now, try later'),
    )
    const { root } = await renderChannel()

    // The rows read plainly: removed bodies, replies and the agent author.
    await expect
      .element(page.getByText('This message was removed.'))
      .toBeVisible()
    await expect
      .element(page.getByText(/^Reply to 12D3Koo…Ve2Xo: Morning!/))
      .toBeInTheDocument()
    await expect
      .element(page.getByText('via release-notes-assistant-with-a-long-name'))
      .toBeInTheDocument()
    await expect.element(page.getByText(longUrl)).toBeInTheDocument()

    // A failed send leads with what didn't happen and keeps the draft.
    const input = page.getByRole('textbox', { name: 'Message' })
    await input.fill('Shipping tonight')
    await userEvent.keyboard('{Enter}')
    await expect
      .element(page.getByRole('alert'))
      .toMatchTextContent(
        "Couldn't send your message: no peer in this space is reachable right now, try later.",
      )
    await expect
      .element(page.getByRole('button', { name: 'Try again' }))
      .toBeVisible()
    await expect.element(input).toHaveValue('Shipping tonight')
    await expect
      .element(page.getByRole('button', { name: 'Send message' }))
      .toBeVisible()

    // Nothing passes the pane edge or scrolls sideways.
    expectNoOverflow(root)
    await page.screenshot({ path: '__screenshots__/chat/narrow-360-send.png' })

    // Trying again sends the kept draft and clears the notice.
    mocks.chat.sendMessage.mockResolvedValueOnce({})
    await page.getByRole('button', { name: 'Try again' }).click()
    await expect.element(input).toHaveValue('')
    expect(mocks.chat.sendMessage).toHaveBeenLastCalledWith('Shipping tonight')
    expect(document.querySelector('[role="alert"]')).toBeNull()
  })

  it('wraps a history failure and a missing name without overflow', async () => {
    // Fail the history read with a long error and leave the name unread.
    const retry = vi.fn()
    mocks.streams = {
      messages: {
        value: null,
        loading: false,
        error: new Error(
          'the channel history could not be read from any device in this space',
        ),
        retry,
      },
      info: { value: null, loading: false, error: null, retry: vi.fn() },
      receipts: ready(noReceipts),
    }
    const { root } = await renderChannel()

    // The failure names what didn't load and offers Retry; Send stays off.
    await expect
      .element(page.getByText(/^Couldn't load the messages: the channel/))
      .toBeVisible()
    await expect
      .element(page.getByText('Channel', { exact: true }))
      .toBeVisible()
    await expect
      .element(page.getByRole('button', { name: 'Send message' }))
      .toBeDisabled()
    expectNoOverflow(root)
    await page.screenshot({
      path: '__screenshots__/chat/narrow-360-failed.png',
    })
    await page.getByRole('button', { name: 'Retry' }).click()
    expect(retry).toHaveBeenCalled()
  })

  it('warns when the name and topic fail while messages still show', async () => {
    // Load the history but fail the channel info watch.
    mocks.streams = {
      messages: { value: history, loading: false, error: null, retry: vi.fn() },
      info: {
        value: null,
        loading: false,
        error: new Error('channel info stream closed'),
        retry: vi.fn(),
      },
      receipts: ready(noReceipts),
    }
    const { root } = await renderChannel()
    await expect
      .element(page.getByTestId('chat-info-failed'))
      .toMatchTextContent(
        /^Couldn't load this channel's name and topic: channel info stream closed/,
      )
    await expect
      .element(page.getByText('This message was removed.'))
      .toBeVisible()
    expectNoOverflow(root)
    await page.screenshot({ path: '__screenshots__/chat/narrow-360-info.png' })
  })
})

const rootKey = 'chat/general/message/0'
const alice = 'alice-the-release-captain-with-a-long-person-id'
const bob = 'bob-' + 'x'.repeat(60)
const carol = 'carol'

// threadMessage is a reply in the thread rooted at rootKey.
function threadMessage(
  index: number,
  personId: string,
  body: string,
): ChatMessageInfo {
  return {
    objectKey: `chat/general/message/${index}`,
    index: BigInt(index),
    personId,
    senderPeerId: longPeer,
    content: buildTextEvent({
      body,
      thread: { rootKey, fallbackReplyKey: rootKey },
    }),
    createdAt: new Date(),
  }
}

// threadHistory is a channel where bob answered alice's question in a
// thread, with long names and an unbroken link a phone pane must wrap.
const threadHistory: ChatMessageInfo[] = [
  {
    objectKey: rootKey,
    index: 0n,
    personId: alice,
    senderPeerId: longPeer,
    text: 'Who ships tonight? ' + longUrl,
    createdAt: new Date(),
  },
  threadMessage(1, bob, 'I can take it, after ' + longUrl),
  {
    objectKey: 'chat/general/message/2',
    index: 2n,
    personId: carol,
    senderPeerId: '12D3KooWBob9xS1kqJ5nYQd8vWc4M7gUo2Tz6Lp3HfRaE1sXyZ',
    text: 'Lunch first',
    createdAt: new Date(),
  },
]

// setThreadStreams loads a history and the reader's read position report.
function setThreadStreams(
  history: ChatMessageInfo[],
  receipts: WatchReadPositionsResponse = { personId: carol, positions: {} },
) {
  mocks.streams = {
    messages: ready(history),
    info: ready({ name: 'general', topic: '' }),
    receipts: ready(receipts),
  }
}

// sentContent returns the content of the last sendContent call.
function sentContent(): ChatMessageContent {
  return mocks.chat.sendContent.mock.lastCall?.[0] as ChatMessageContent
}

// sentEventJson returns the event JSON of the last sendContent call.
function sentEventJson(): string | undefined {
  const content = sentContent().content
  return content?.case === 'event' ? content.value.contentJson : undefined
}

describe.each([
  [360, 640],
  [412, 915],
])('Chat channel threads, mentions and reads at %ix%i', (width, height) => {
  afterEach(async () => {
    await cleanup()
    resetChat()
  })

  it('opens a thread over the channel, replies in it and goes back', async () => {
    // Show the thread summary under its root.
    setThreadStreams(threadHistory)
    const { root, rerender } = await renderChannel(width, height)
    const summary = page.getByRole('button', { name: /^Open thread, 1 reply/ })
    await expect.element(summary).toBeVisible()
    await expect.element(summary).toHaveAttribute('aria-expanded', 'false')
    expectNoOverflow(root)

    // Open the thread; it covers the channel with a back button.
    await summary.click()
    const thread = page.getByRole('complementary', { name: 'Thread' })
    await expect.element(thread).toBeVisible()
    await expect
      .element(thread.getByRole('button', { name: 'Back to channel' }))
      .toBeVisible()
    await expect
      .element(thread.getByRole('button', { name: 'Close thread' }))
      .not.toBeInTheDocument()
    await expect
      .element(thread.getByText(/^I can take it, after /))
      .toBeVisible()
    await expect
      .element(thread.getByText('1 reply', { exact: false }))
      .toBeVisible()
    expectNoOverflow(root)
    await page.screenshot({
      path: `__screenshots__/chat/thread-${width}x${height}.png`,
    })

    // Reply in the thread: the reply carries the m.thread relation.
    const reply = thread.getByRole('textbox', { name: 'Reply' })
    await reply.fill('Shipping at nine')
    await userEvent.keyboard('{Enter}')
    await expect.element(reply).toHaveValue('')
    expect(mocks.chat.sendMessage).not.toHaveBeenCalled()
    const sent = sentContent()
    const event = sent.content?.case === 'event' ? sent.content.value : null
    expect(event?.relation?.type).toBe('m.thread')
    expect(event?.relation?.targetKey).toBe(rootKey)

    // The watch reports the reply, and the open thread shows it.
    setThreadStreams([
      ...threadHistory,
      threadMessage(3, carol, 'Shipping at nine'),
    ])
    expect(messageTimeline(threadMessage(3, carol, 'x'))).toBe(rootKey)
    await rerender()
    await expect.element(thread.getByText('Shipping at nine')).toBeVisible()
    await expect
      .element(thread.getByText('2 replies', { exact: false }))
      .toBeVisible()
    expectNoOverflow(root)

    // Go back to the channel, whose summary counts both replies.
    await thread.getByRole('button', { name: 'Back to channel' }).click()
    expect(document.querySelector('aside[aria-label="Thread"]')).toBeNull()
    await expect
      .element(page.getByRole('button', { name: /^Open thread, 2 replies/ }))
      .toBeVisible()
    expect(document.querySelector('[role="alert"]')).toBeNull()
    expectNoOverflow(root)
  })

  it('picks a mention from the @ menu and sends m.mentions', async () => {
    // Open the mention menu on @ in the channel composer.
    setThreadStreams(threadHistory)
    const { root } = await renderChannel(width, height)
    const input = page.getByRole('textbox', { name: 'Message' })
    await input.click()
    await userEvent.keyboard('Ping @')
    const menu = page.getByRole('listbox', { name: 'Mention someone' })
    await expect.element(menu).toBeVisible()
    await expect.element(input).toHaveAttribute('aria-autocomplete', 'list')
    await expect
      .element(menu.getByRole('option', { name: `@${bob}` }))
      .toBeVisible()
    await expect
      .element(menu.getByRole('option', { name: /^@room/ }))
      .toBeVisible()
    expectNoOverflow(root)
    await page.screenshot({
      path: `__screenshots__/chat/mention-${width}x${height}.png`,
    })

    // The arrows move the highlight and Escape closes the menu.
    const options = menu.getByRole('option')
    await expect
      .element(options.first())
      .toHaveAttribute('aria-selected', 'true')
    await userEvent.keyboard('{ArrowDown}')
    await expect
      .element(options.nth(1))
      .toHaveAttribute('aria-selected', 'true')
    await userEvent.keyboard('{ArrowUp}')
    await expect
      .element(options.first())
      .toHaveAttribute('aria-selected', 'true')
    await userEvent.keyboard('{Escape}')
    expect(document.querySelector('[role="listbox"]')).toBeNull()

    // Typing a new token reopens it; Tab picks the highlighted person.
    await userEvent.keyboard(' @b')
    await expect.element(menu).toBeVisible()
    await userEvent.keyboard('{Tab}')
    await expect.element(input).toHaveValue(`Ping @ @${bob} `)
    expect(document.querySelector('[role="listbox"]')).toBeNull()

    // A click picks the room from a reopened menu.
    await userEvent.keyboard('and @ro')
    await menu.getByRole('option', { name: /^@room/ }).click()
    await expect.element(input).toHaveValue(`Ping @ @${bob} and @room `)

    // Enter sends with the menu closed, carrying both mentions.
    await userEvent.keyboard('{Enter}')
    await expect.element(input).toHaveValue('')
    expect(parseMentions(sentEventJson())).toEqual({
      userIds: [bob],
      room: true,
    })
    expect(mocks.chat.sendMessage).not.toHaveBeenCalled()
    expectNoOverflow(root)
  })

  it('advances the read position once per new message seen', async () => {
    // Showing the newest message advances the channel position once.
    setThreadStreams(threadHistory)
    const { root, rerender } = await renderChannel(width, height)
    await expect
      .poll(() => mocks.chat.updateReadPosition.mock.calls.length)
      .toBe(1)
    expect(mocks.chat.updateReadPosition.mock.calls[0]?.slice(0, 2)).toEqual([
      3n,
      undefined,
    ])

    // The watch reporting that position sends nothing more.
    const caughtUp: WatchReadPositionsResponse = {
      personId: carol,
      positions: { [carol]: { nextIndex: 3n } },
    }
    setThreadStreams(threadHistory, caughtUp)
    await rerender()
    await rerender()

    // Opening a thread the channel position covers sends nothing.
    await page.getByRole('button', { name: /^Open thread, 1 reply/ }).click()
    await expect
      .element(page.getByRole('complementary', { name: 'Thread' }))
      .toBeVisible()
    expect(mocks.chat.updateReadPosition).toHaveBeenCalledTimes(1)

    // A new reply in the open thread advances only the thread position.
    setThreadStreams(
      [...threadHistory, threadMessage(3, bob, 'Done, tagged it')],
      caughtUp,
    )
    await rerender()
    await expect
      .poll(() => mocks.chat.updateReadPosition.mock.calls.length)
      .toBe(2)
    expect(mocks.chat.updateReadPosition.mock.calls[1]?.slice(0, 2)).toEqual([
      4n,
      rootKey,
    ])
    expect(document.querySelector('[role="alert"]')).toBeNull()
    expectNoOverflow(root)
  })
})

describe('Chat channel thread at desktop width', () => {
  afterEach(async () => {
    await cleanup()
    resetChat()
  })

  it('opens the thread beside the channel and closes it', async () => {
    // Open the thread; the channel stays readable beside it.
    setThreadStreams(threadHistory)
    const { root } = await renderChannel(1280, 800)
    await page.getByRole('button', { name: /^Open thread, 1 reply/ }).click()
    const thread = page.getByRole('complementary', { name: 'Thread' })
    await expect.element(thread).toBeVisible()
    await expect.element(page.getByText('Lunch first')).toBeVisible()
    await expect
      .element(thread.getByRole('button', { name: 'Back to channel' }))
      .not.toBeInTheDocument()
    expectNoOverflow(root)

    // Close returns to the channel alone.
    await thread.getByRole('button', { name: 'Close thread' }).click()
    expect(document.querySelector('aside[aria-label="Thread"]')).toBeNull()
  })
})
