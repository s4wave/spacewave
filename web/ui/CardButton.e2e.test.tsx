/**
 * E2E tests for the shared cards' actions in a real browser: every rank is one
 * 28px box, and each card's keys and presses still answer.
 */
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render } from 'vitest-browser-react'
import { page, userEvent } from 'vitest/browser'

import '@s4wave/web/style/app.css'

import { ApprovalExpired } from './ApprovalExpired.js'
import { CardButton } from './CardButton.js'

describe('CardButton', () => {
  afterEach(() => void cleanup())

  it('draws every rank in one 28px box', async () => {
    await render(
      <div className="flex">
        {(['primary', 'secondary', 'quiet'] as const).map((rank) => (
          <CardButton key={rank} label={rank} rank={rank}>
            Send
          </CardButton>
        ))}
        <CardButton label="Next" iconOnly icon={<svg className="size-3.5" />} />
      </div>,
    )
    const boxes = page
      .getByRole('button')
      .elements()
      .map((el) => el.getBoundingClientRect())
    expect(boxes.map((b) => b.height)).toEqual([28, 28, 28, 28])
    expect(boxes[1].width).toBe(boxes[0].width)
    expect(boxes[2].width).toBe(boxes[0].width)
    expect(boxes[3].width).toBe(28)
  })

  it('answers an approval by press and by key', async () => {
    const onApprove = vi.fn()
    const onDecline = vi.fn()
    await render(
      <ApprovalExpired
        title="Run the viewer"
        status="waiting"
        onApprove={onApprove}
        onDecline={onDecline}
      />,
    )
    await userEvent.click(page.getByRole('button', { name: 'Decline' }))
    expect(onDecline).toHaveBeenCalledOnce()
    page.getByRole('group', { name: 'Run the viewer' }).element().focus()
    await userEvent.keyboard('{Enter}')
    expect(onApprove).toHaveBeenCalledOnce()
  })
})
