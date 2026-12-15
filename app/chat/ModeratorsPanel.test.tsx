import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { ModeratorsPanel } from './ModeratorsPanel.js'

afterEach(() => {
  cleanup()
})

// renderPanel draws an owner's panel over a channel listing dave.
function renderPanel(
  onUpdate: (add: string[], remove: string[]) => Promise<void>,
) {
  const onClose = vi.fn()
  render(
    <ModeratorsPanel
      moderators={['dave']}
      canManage={true}
      candidates={['erin']}
      selfPersonId="dave"
      onUpdate={onUpdate}
      onClose={onClose}
    />,
  )
  return { onClose }
}

describe('ModeratorsPanel', () => {
  it('adds a typed person and clears the field', async () => {
    const onUpdate = vi.fn().mockResolvedValue(undefined)
    renderPanel(onUpdate)
    expect(screen.getByText('(you)')).toBeDefined()

    // A typed person ID is trimmed and added.
    const field = screen.getByLabelText('Person ID') as HTMLInputElement
    fireEvent.change(field, { target: { value: '  frank ' } })
    fireEvent.submit(field.closest('form')!)
    expect(onUpdate).toHaveBeenCalledWith(['frank'], [])
    await waitFor(() => expect(field.value).toBe(''))
  })

  it('explains a refused change and keeps the typed person', async () => {
    const onUpdate = vi
      .fn()
      .mockRejectedValue(
        new Error('only a space owner changes chat moderators'),
      )
    renderPanel(onUpdate)

    // The refusal reads as what didn't happen, then the error's words.
    const field = screen.getByLabelText('Person ID') as HTMLInputElement
    fireEvent.change(field, { target: { value: 'frank' } })
    fireEvent.submit(field.closest('form')!)
    expect((await screen.findByRole('alert')).textContent).toBe(
      "Couldn't add frank: only a space owner changes chat moderators",
    )
    expect(field.value).toBe('frank')
  })

  it('disables every change while one is in flight', async () => {
    let finish = () => {}
    const onUpdate = vi.fn(
      () =>
        new Promise<void>((resolve) => {
          finish = resolve
        }),
    )
    renderPanel(onUpdate)

    // Removing dave locks both presses until the change settles.
    fireEvent.click(screen.getByRole('button', { name: 'Remove dave' }))
    expect(screen.getByText('Removing…')).toBeDefined()
    expect(
      screen.getByRole('button', { name: 'Add erin' }).hasAttribute('disabled'),
    ).toBe(true)
    finish()
    await waitFor(() =>
      expect(
        screen
          .getByRole('button', { name: 'Add erin' })
          .hasAttribute('disabled'),
      ).toBe(false),
    )
    expect(onUpdate).toHaveBeenCalledTimes(1)
  })

  it('closes on Escape', () => {
    const { onClose } = renderPanel(vi.fn())
    fireEvent.keyDown(screen.getByLabelText('Person ID'), { key: 'Escape' })
    expect(onClose).toHaveBeenCalled()
  })
})
