import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import {
  TerminalFrameKind,
  type TerminalFrame,
} from '@s4wave/sdk/terminal/terminal.pb.js'

import { CliTerminalSession } from './CliTerminalSession.js'
import { TerminalPane, type TerminalPaneConnector } from './TerminalPane.js'

const h = vi.hoisted(() => ({ dispose: vi.fn() }))

vi.mock('@xterm/xterm', () => ({
  Terminal: class {
    cols = 80
    rows = 24
    loadAddon() {}
    open() {}
    focus() {}
    onData() {
      return { dispose() {} }
    }
    write() {}
    writeln() {}
    dispose() {
      h.dispose()
    }
  },
}))

vi.mock('@xterm/addon-fit', () => ({
  FitAddon: class {
    fit() {}
  },
}))

afterEach(() => {
  cleanup()
  h.dispose.mockReset()
})

describe('CliTerminalSession', () => {
  it('cancels a plugin that reads nothing', () => {
    // Attach a pane to a stream that never takes a frame.
    let promptSignal: AbortSignal | undefined
    const session = new CliTerminalSession(async function* (_frames, signal) {
      promptSignal = signal
      await new Promise<void>((resolve) =>
        signal.addEventListener('abort', () => resolve(), { once: true }),
      )
      yield* [] as TerminalFrame[]
    })
    session.attach((async function* () {})(), new AbortController().signal)
    expect(promptSignal?.aborted).toBe(false)

    session.dispose()
    expect(promptSignal?.aborted).toBe(true)
  })

  it('lets its pane close and retry', async () => {
    // Fail each attempt as a plugin restart does, with a new stream per attempt.
    let attempts = 0
    const connect: TerminalPaneConnector = async function* (frames) {
      attempts++
      for await (const _frame of frames) {
        yield { kind: TerminalFrameKind.ERROR, error: 'cli-session-failed' }
        return
      }
    }
    let session = new CliTerminalSession(connect)
    const connectTerminal: TerminalPaneConnector = (frames, signal) => {
      if (session.ended) session = new CliTerminalSession(connect)
      return session.attach(frames, signal)
    }
    const { unmount } = render(
      <TerminalPane session="cli" connectTerminal={connectTerminal} />,
    )

    // Retry starts a new attempt once the old one closed its terminal.
    await screen.findByText('CLI session failed')
    screen.getByRole('button', { name: 'Retry' }).click()
    await vi.waitFor(() => expect(attempts).toBe(2))
    expect(h.dispose).toHaveBeenCalledTimes(1)

    unmount()
    await vi.waitFor(() => expect(h.dispose).toHaveBeenCalledTimes(2))
  })
})
