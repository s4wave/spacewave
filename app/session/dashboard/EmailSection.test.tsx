import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { EmailInfo } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'
import type { EmailManagement } from '@s4wave/web/hooks/useEmailManagement.js'

import { EmailSection } from './EmailSection.js'

const setPrimaryEmail = vi.hoisted(() => vi.fn())
const mockUseEmailManagement = vi.hoisted(() => vi.fn())

vi.mock('@s4wave/web/hooks/useEmailManagement.js', () => ({
  useEmailManagement: mockUseEmailManagement,
}))

function mockEmails(emails: EmailInfo[], more: Partial<EmailManagement> = {}) {
  mockUseEmailManagement.mockReturnValue({
    emails,
    loading: false,
    verifyingEmail: null,
    code: '',
    retryAfter: 0,
    sendingCode: null,
    removingEmail: null,
    settingPrimary: null,
    setPrimaryEmail,
    ...more,
  })
}

function renderEmails(emails: EmailInfo[]) {
  mockEmails(emails)
  render(<EmailSection />)
}

describe('EmailSection', () => {
  beforeEach(() => {
    setPrimaryEmail.mockReset()
    setPrimaryEmail.mockResolvedValue(true)
  })
  afterEach(cleanup)

  it('offers Remove only for an address that can go', () => {
    renderEmails([
      { email: 'main@example.com', verified: true, primary: true },
      { email: 'new@example.com', verified: false },
    ])

    expect(screen.getByText('Primary · Verified')).toBeDefined()
    expect(screen.getByText('Not verified')).toBeDefined()
    expect(
      screen.queryByRole('button', { name: 'Remove main@example.com' }),
    ).toBeNull()
    expect(
      screen.getByRole('button', { name: 'Remove new@example.com' }),
    ).toBeDefined()
  })

  it('changes the primary address only after its row asks', async () => {
    renderEmails([
      { email: 'main@example.com', verified: true, primary: true },
      { email: 'work@example.com', verified: true },
    ])

    // Cancel closes the question and changes nothing.
    fireEvent.click(screen.getByRole('button', { name: 'Make primary' }))
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByRole('status')).toBeNull()

    fireEvent.click(screen.getByRole('button', { name: 'Make primary' }))
    expect(setPrimaryEmail).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Make primary' }))
    await vi.waitFor(() =>
      expect(screen.queryByRole('button', { name: 'Cancel' })).toBeNull(),
    )
    expect(setPrimaryEmail).toHaveBeenCalledWith('work@example.com')
  })

  it('keeps the question of one address when another becomes primary', async () => {
    const updated = Promise.withResolvers<boolean>()
    setPrimaryEmail.mockReturnValueOnce(updated.promise)
    renderEmails([
      { email: 'main@example.com', verified: true, primary: true },
      { email: 'work@example.com', verified: true },
      { email: 'home@example.com', verified: true },
    ])

    // Ask about home while work is being made primary.
    const [work, home] = screen.getAllByRole('button', { name: 'Make primary' })
    fireEvent.click(work)
    fireEvent.click(screen.getAllByRole('button', { name: 'Make primary' })[0])
    expect(setPrimaryEmail).toHaveBeenCalledWith('work@example.com')
    fireEvent.click(home)
    await act(async () => updated.resolve(true))

    expect(screen.getByRole('status')).toBeDefined()
    expect(home.textContent).toBe('Cancel')
  })

  it('puts the focus of a new address in its code field', async () => {
    // Add an address, whose row arrives after the request ends.
    const main = { email: 'main@example.com', verified: true, primary: true }
    const added = { email: 'new@example.com', verified: false }
    const addEmail = vi.fn().mockResolvedValue(true)
    mockEmails([main], { addEmail })
    const { rerender } = render(<EmailSection />)
    fireEvent.click(screen.getByRole('button', { name: 'Add email' }))
    fireEvent.change(screen.getByLabelText('New email'), {
      target: { value: added.email },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Send code' }))
    await screen.findByRole('button', { name: 'Add email' })
    expect(addEmail).toHaveBeenCalledWith(added.email)
    mockEmails([main, added], { addEmail, verifyingEmail: added.email })
    rerender(<EmailSection />)

    const code = screen.getByLabelText('Verification code for new@example.com')
    expect(document.activeElement).toBe(code)

    // A later change to the list leaves the focus where the person put it.
    const again = screen.getByRole('button', { name: 'Send again' })
    again.focus()
    mockEmails([main, { ...added }], { addEmail, verifyingEmail: added.email })
    rerender(<EmailSection />)
    expect(document.activeElement).toBe(again)
  })
})
