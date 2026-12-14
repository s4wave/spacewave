import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'

import { ChatMessageViewer } from './ChatMessageViewer.js'

const mocks = vi.hoisted(() => ({
  block: {
    value: null as unknown,
    loading: false,
    error: null as Error | null,
    retry: vi.fn(),
  },
}))

vi.mock('@s4wave/web/forge/useForgeBlockData.js', () => ({
  useForgeBlock: () => mocks.block,
}))

vi.mock('@s4wave/web/object/ViewerBar.js', () => ({
  ViewerBar: ({ title }: { title: string }) => <h1>{title}</h1>,
}))

// props are the viewer props the mocked block read ignores.
const props = {
  objectInfo: {},
  worldState: {},
  objectState: undefined,
} as unknown as ObjectViewerComponentProps

afterEach(() => {
  cleanup()
  mocks.block.retry.mockClear()
})

describe('ChatMessageViewer', () => {
  it('labels who sent the message and when in plain words', () => {
    mocks.block.value = {
      senderPeerId: 'peer-a',
      createdAt: new Date('2026-08-11T12:30:00Z'),
      replyToKey: 'chat/general/message/0',
      content: { content: { case: 'text', value: 'hello there' } },
    }
    mocks.block.error = null
    render(<ChatMessageViewer {...props} />)
    expect(screen.getByText('Sent by')).toBeDefined()
    expect(screen.getByText('Sent')).toBeDefined()
    expect(screen.getByText('Reply to')).toBeDefined()
    expect(screen.getByText('hello there')).toBeDefined()
    expect(screen.queryByText('Sender Peer ID')).toBeNull()
  })

  it('says a removed message was removed', () => {
    mocks.block.value = { senderPeerId: 'peer-a', redactedByKey: 'm/9' }
    mocks.block.error = null
    render(<ChatMessageViewer {...props} />)
    expect(screen.getByText('This message was removed.')).toBeDefined()
  })

  it('leads a failed read with what did not load and offers Retry', () => {
    mocks.block.value = null
    mocks.block.error = new Error('block not found')
    render(<ChatMessageViewer {...props} />)
    expect(
      screen.getByText("Couldn't load this message: block not found"),
    ).toBeDefined()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(mocks.block.retry).toHaveBeenCalledOnce()
  })
})
