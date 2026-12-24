/**
 * E2E tests for PromptBar's keys in a real browser: Enter sends, Shift+Enter
 * starts a new line, an open menu takes Enter for its pick, and an Enter that
 * confirms an IME candidate does neither.
 */
import { useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render } from 'vitest-browser-react'
import { page, userEvent } from 'vitest/browser'

import '@s4wave/web/style/app.css'

import { PromptBar } from './PromptBar.js'

function Bar({
  onSend,
  busy,
}: {
  onSend: (draft: string) => void
  busy?: boolean
}) {
  const [draft, setDraft] = useState('')
  return (
    <PromptBar
      draft={draft}
      onDraft={setDraft}
      onSend={() => onSend(draft)}
      canSend={draft.trim() !== '' && !busy}
      commands={[{ key: 'compact', name: 'compact' }]}
    />
  )
}

const field = () => page.getByLabelText('Message')

describe('PromptBar', () => {
  afterEach(() => void cleanup())

  it('sends on Enter and starts a line on Shift+Enter', async () => {
    const onSend = vi.fn()
    await render(<Bar onSend={onSend} />)
    await userEvent.click(field())
    await userEvent.keyboard('one{Shift>}{Enter}{/Shift}two')
    await expect.element(field()).toHaveValue('one\ntwo')
    expect(onSend).not.toHaveBeenCalled()
    await userEvent.keyboard('{Enter}')
    expect(onSend).toHaveBeenCalledExactlyOnceWith('one\ntwo')
    await expect.element(field()).toHaveValue('one\ntwo')
  })

  it('leaves a draft alone when it cannot be sent', async () => {
    const onSend = vi.fn()
    await render(<Bar onSend={onSend} busy />)
    await userEvent.click(field())
    await userEvent.keyboard('one{Enter}')
    await expect.element(field()).toHaveValue('one')
    expect(onSend).not.toHaveBeenCalled()
  })

  it('gives Enter to an open menu first', async () => {
    const onSend = vi.fn()
    await render(<Bar onSend={onSend} />)
    await userEvent.click(field())
    await userEvent.keyboard('/com{Enter}')
    await expect.element(field()).toHaveValue('/compact ')
    expect(onSend).not.toHaveBeenCalled()
  })

  it('leaves an Enter that confirms an IME candidate to the composition', async () => {
    const onSend = vi.fn()
    await render(<Bar onSend={onSend} />)
    await userEvent.fill(field(), 'かな')
    const enter = (init: KeyboardEventInit) =>
      field()
        .element()
        .dispatchEvent(
          new KeyboardEvent('keydown', {
            key: 'Enter',
            bubbles: true,
            ...init,
          }),
        )
    enter({ isComposing: true })
    enter({ keyCode: 229 })
    expect(onSend).not.toHaveBeenCalled()
    enter({ keyCode: 13 })
    expect(onSend).toHaveBeenCalledOnce()
  })
})
