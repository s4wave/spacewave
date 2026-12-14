import { afterEach, describe, expect, it, vi } from 'vitest'
import { page, userEvent } from 'vitest/browser'
import { cleanup, render } from 'vitest-browser-react'

import '@s4wave/web/style/app.css'

import { ChatChannelViewer } from './ChatChannelViewer.js'

// StreamState is what the mocked useStreamingResource returns for one watch.
interface StreamState {
  value: unknown
  loading: boolean
  error: Error | null
  retry: () => void
}

const mocks = vi.hoisted(() => ({
  sendMessage: vi.fn(),
  streams: {} as Record<'messages' | 'info', StreamState>,
}))

vi.mock('@s4wave/web/hooks/useAccessTypedHandle.js', () => ({
  useAccessTypedHandle: () => ({
    value: { sendMessage: mocks.sendMessage },
    loading: false,
    error: null,
    retry: () => {},
  }),
}))

// useStreamingResource answers each watch by the ChatHandle method its
// callback calls, so the channel's history and its name read separately.
vi.mock('@aptre/bldr-sdk/hooks/useStreamingResource.js', () => ({
  useStreamingResource: (
    _handle: unknown,
    fn: (chat: unknown, signal: AbortSignal) => 'messages' | 'info',
  ) =>
    mocks.streams[
      fn(
        { watchMessages: () => 'messages', watchChannelInfo: () => 'info' },
        new AbortController().signal,
      )
    ],
}))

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

// renderChannel draws the channel viewer in a phone-width pane.
async function renderChannel() {
  await page.viewport(360, 640)
  const screen = await render(
    <div className="viewer-pane bg-background-primary h-160 w-90">
      <ChatChannelViewer
        objectInfo={objectInfo}
        worldState={{ value: null } as never}
      />
    </div>,
  )
  return screen.container.firstElementChild as HTMLElement
}

describe('Chat channel at 360px', () => {
  afterEach(async () => {
    await cleanup()
    mocks.sendMessage.mockReset()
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
    }
    mocks.sendMessage.mockRejectedValueOnce(
      new Error('no peer in this space is reachable right now, try later'),
    )
    const root = await renderChannel()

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
    mocks.sendMessage.mockResolvedValueOnce({})
    await page.getByRole('button', { name: 'Try again' }).click()
    await expect.element(input).toHaveValue('')
    expect(mocks.sendMessage).toHaveBeenLastCalledWith('Shipping tonight')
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
    }
    const root = await renderChannel()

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
    }
    const root = await renderChannel()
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
