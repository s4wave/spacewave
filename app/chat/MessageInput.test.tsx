import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { MessageInput } from './MessageInput.js'

afterEach(cleanup)

describe('MessageInput', () => {
  it('sends a trimmed message with Enter and clears the successful draft', async () => {
    const onSend = vi.fn(async () => {})
    render(<MessageInput onSend={onSend} />)
    const input = screen.getByRole('textbox', { name: 'Message' })
    fireEvent.change(input, { target: { value: '  hello channel  ' } })
    fireEvent.keyDown(input, { key: 'Enter' })
    await waitFor(() =>
      expect(onSend).toHaveBeenCalledWith({
        text: 'hello channel',
        mentions: null,
      }),
    )
    await waitFor(() => expect((input as HTMLTextAreaElement).value).toBe(''))
    expect(document.activeElement).toBe(input)
  })

  it('keeps a failed draft and lets the reader retry', async () => {
    const onSend = vi
      .fn()
      .mockRejectedValueOnce(new Error('Peer unavailable'))
      .mockResolvedValueOnce(undefined)
    render(<MessageInput onSend={onSend} />)
    const input = screen.getByRole('textbox', { name: 'Message' })
    fireEvent.change(input, { target: { value: 'still here' } })
    fireEvent.click(screen.getByRole('button', { name: 'Send message' }))
    const alert = await screen.findByRole('alert')
    expect(alert.textContent).toContain(
      "Couldn't send your message: Peer unavailable.",
    )
    expect(alert.textContent).toContain('still in the box below')
    expect((input as HTMLTextAreaElement).value).toBe('still here')
    await waitFor(() => expect(document.activeElement).toBe(input))
    fireEvent.click(screen.getByRole('button', { name: 'Send message' }))
    await waitFor(() => expect(onSend).toHaveBeenCalledTimes(2))
    await waitFor(() => expect((input as HTMLTextAreaElement).value).toBe(''))
  })

  it('retries a failed send from the notice', async () => {
    const onSend = vi
      .fn()
      .mockRejectedValueOnce('')
      .mockResolvedValueOnce(undefined)
    render(<MessageInput onSend={onSend} />)
    const input = screen.getByRole('textbox', { name: 'Message' })
    fireEvent.change(input, { target: { value: 'again' } })
    fireEvent.keyDown(input, { key: 'Enter' })
    expect((await screen.findByRole('alert')).textContent).toContain(
      "Couldn't send your message: Something went wrong.",
    )
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }))
    await waitFor(() =>
      expect(onSend).toHaveBeenLastCalledWith({
        text: 'again',
        mentions: null,
      }),
    )
    await waitFor(() => expect(screen.queryByRole('alert')).toBeNull())
  })

  it('uses Shift+Enter for a newline and disables empty sends', () => {
    const onSend = vi.fn(async () => {})
    render(<MessageInput onSend={onSend} />)
    const input = screen.getByRole('textbox', { name: 'Message' })
    expect(
      (
        screen.getByRole('button', {
          name: 'Send message',
        }) as HTMLButtonElement
      ).disabled,
    ).toBe(true)
    fireEvent.change(input, { target: { value: 'line one' } })
    fireEvent.keyDown(input, { key: 'Enter', shiftKey: true })
    expect(onSend).not.toHaveBeenCalled()
  })

  it('opens the mention menu on @ and filters it as the reader types', () => {
    // Type an @ in a composer that knows two people.
    render(<MessageInput onSend={vi.fn(async () => {})} people={people} />)
    const input = screen.getByRole('textbox', { name: 'Message' })
    type(input, 'hi @')

    // Every person and the room are offered, the first highlighted.
    const menu = screen.getByRole('listbox', { name: 'Mention someone' })
    expect(optionNames()).toEqual([
      '@alice',
      '@bob-builder',
      '@roomEveryone in this channel',
    ])
    expect(input.getAttribute('aria-controls')).toBe(menu.id)
    expect(input.getAttribute('aria-activedescendant')).toBe(
      screen.getAllByRole('option')[0]?.id,
    )

    // Typing narrows the menu, and a query no one matches closes it.
    type(input, 'hi @bo')
    expect(optionNames()).toEqual(['@bob-builder'])
    type(input, 'hi @zz')
    expect(screen.queryByRole('listbox')).toBeNull()
    expect(input.getAttribute('aria-activedescendant')).toBeNull()
  })

  it('picks a mention with the arrows and Enter without sending', async () => {
    // Open the menu and move down to bob.
    const onSend = vi.fn(async () => {})
    render(<MessageInput onSend={onSend} people={people} />)
    const input = screen.getByRole('textbox', { name: 'Message' })
    type(input, '@')
    fireEvent.keyDown(input, { key: 'ArrowDown' })
    expect(selectedOption()).toBe('@bob-builder')
    fireEvent.keyDown(input, { key: 'ArrowUp' })
    fireEvent.keyDown(input, { key: 'ArrowUp' })
    expect(selectedOption()).toBe('@roomEveryone in this channel')
    fireEvent.keyDown(input, { key: 'ArrowDown' })
    fireEvent.keyDown(input, { key: 'ArrowDown' })

    // Enter picks bob into the draft and leaves the message unsent.
    fireEvent.keyDown(input, { key: 'Enter' })
    expect(onSend).not.toHaveBeenCalled()
    expect((input as HTMLTextAreaElement).value).toBe('@bob-builder ')
    expect(screen.queryByRole('listbox')).toBeNull()

    // With the menu closed, Enter sends bob's mention with the text.
    type(input, '@bob-builder can you check?')
    fireEvent.keyDown(input, { key: 'Enter' })
    await waitFor(() =>
      expect(onSend).toHaveBeenCalledWith({
        text: '@bob-builder can you check?',
        mentions: { userIds: ['bob-builder'], room: false },
      }),
    )
  })

  it('picks a mention with Tab and by tapping, including @room', async () => {
    // Tab picks the highlighted person.
    const onSend = vi.fn(async () => {})
    render(<MessageInput onSend={onSend} people={people} />)
    const input = screen.getByRole('textbox', { name: 'Message' })
    type(input, '@al')
    fireEvent.keyDown(input, { key: 'Tab' })
    expect((input as HTMLTextAreaElement).value).toBe('@alice ')

    // A tap on @room picks the room after alice.
    type(input, '@alice @r')
    fireEvent.mouseDown(screen.getByRole('option', { name: /@room/ }))
    fireEvent.click(screen.getByRole('option', { name: /@room/ }))
    expect((input as HTMLTextAreaElement).value).toBe('@alice @room ')

    // Sending carries both mentions.
    fireEvent.click(screen.getByRole('button', { name: 'Send message' }))
    await waitFor(() =>
      expect(onSend).toHaveBeenCalledWith({
        text: '@alice @room',
        mentions: { userIds: ['alice'], room: true },
      }),
    )
  })

  it('closes the menu with Escape and keeps Enter sending', async () => {
    // Escape closes the menu on the current token without editing it.
    const onSend = vi.fn(async () => {})
    render(<MessageInput onSend={onSend} people={people} />)
    const input = screen.getByRole('textbox', { name: 'Message' })
    type(input, 'mail me @ali')
    fireEvent.keyDown(input, { key: 'Escape' })
    expect(screen.queryByRole('listbox')).toBeNull()

    // Enter now sends the text as typed, with no mention chosen.
    fireEvent.keyDown(input, { key: 'Enter' })
    await waitFor(() =>
      expect(onSend).toHaveBeenCalledWith({
        text: 'mail me @ali',
        mentions: null,
      }),
    )
  })

  it('drops a picked mention the reader deleted from the draft', async () => {
    // Pick alice, then replace the draft with text that no longer names her.
    const onSend = vi.fn(async () => {})
    render(<MessageInput onSend={onSend} people={people} />)
    const input = screen.getByRole('textbox', { name: 'Message' })
    type(input, '@a')
    fireEvent.keyDown(input, { key: 'Enter' })
    type(input, 'never mind')

    // The send carries no mentions.
    fireEvent.keyDown(input, { key: 'Enter' })
    await waitFor(() =>
      expect(onSend).toHaveBeenCalledWith({
        text: 'never mind',
        mentions: null,
      }),
    )
  })
})

const people = ['alice', 'bob-builder']

// type replaces the draft with text and puts the caret at its end.
function type(input: HTMLElement, text: string) {
  fireEvent.change(input, {
    target: { value: text, selectionStart: text.length },
  })
}

// optionNames lists the open mention menu's entries.
function optionNames(): string[] {
  return screen.getAllByRole('option').map((option) => option.textContent ?? '')
}

// selectedOption names the highlighted mention menu entry.
function selectedOption(): string {
  return (
    screen
      .getAllByRole('option')
      .find((option) => option.getAttribute('aria-selected') === 'true')
      ?.textContent ?? ''
  )
}
