import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { EmailInfo } from '@s4wave/sdk/provider/spacewave/spacewave.pb.js'

import { EmailSection } from './EmailSection.js'

const setPrimaryEmail = vi.hoisted(() => vi.fn())
const mockUseEmailManagement = vi.hoisted(() => vi.fn())

vi.mock('@s4wave/web/hooks/useEmailManagement.js', () => ({
  useEmailManagement: mockUseEmailManagement,
}))

function renderEmails(emails: EmailInfo[]) {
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
  })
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
})
