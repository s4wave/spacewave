import type { ButtonHTMLAttributes } from 'react'
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { PlanControls } from './PlanControls.js'

const mockNavigate = vi.hoisted(() => vi.fn())
const mockReactivateSubscription = vi.hoisted(() => vi.fn())
const mockStartCheckout = vi.hoisted(() => vi.fn())
const mockBillingState = vi.hoisted(() => ({
  billingAccountId: 'ba_test',
}))
const mockPath = vi.hoisted(() => ({ value: '/u/1/billing/ba_test' }))
const mockCheckout = vi.hoisted(() => ({
  polling: false,
  showRetry: false,
}))
const mockCreateBillingPortal = vi.hoisted(() => vi.fn())

vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  SessionContext: {
    useContext: () => ({
      value: {
        spacewave: {
          reactivateSubscription: mockReactivateSubscription,
          createBillingPortal: mockCreateBillingPortal,
        },
      },
    }),
  },
}))

vi.mock('@s4wave/web/router/router-context.js', () => ({
  useNavigate: () => mockNavigate,
  usePath: () => mockPath.value,
}))

vi.mock('../provider/spacewave/useBillingAccountCheckout.js', () => ({
  useBillingAccountCheckout: () => ({
    continueCheckout: vi.fn(),
    error: null,
    polling: mockCheckout.polling,
    showRetry: mockCheckout.showRetry,
    startCheckout: mockStartCheckout,
  }),
}))

vi.mock('./billing-state-context.js', () => ({
  useBillingStateContext: () => mockBillingState,
}))

vi.mock('@s4wave/web/ui/DashboardButton.js', () => ({
  DashboardButton: (props: ButtonHTMLAttributes<HTMLButtonElement>) => (
    <button {...props} />
  ),
}))

vi.mock('@s4wave/sdk/provider/spacewave/spacewave.pb.js', () => ({
  BillingStatus: {
    BillingStatus_ACTIVE: 2,
    BillingStatus_TRIALING: 3,
    BillingStatus_CANCELED: 5,
  },
}))

describe('PlanControls', () => {
  beforeEach(() => {
    mockNavigate.mockReset()
    mockReactivateSubscription.mockReset()
    mockStartCheckout.mockReset()
    mockCreateBillingPortal.mockReset()
    mockCheckout.polling = false
    mockCheckout.showRetry = false
    window.location.hash = '#/u/1/billing/ba_test'
    mockPath.value = '/u/1/billing/ba_test'
  })

  afterEach(() => {
    cleanup()
  })

  it('starts checkout for the same billing account when reactivation needs checkout', async () => {
    mockReactivateSubscription.mockResolvedValue({ needsCheckout: true })

    render(<PlanControls status={5} showSelfService={true} />)
    fireEvent.click(
      screen.getByRole('button', { name: 'Reactivate subscription' }),
    )

    await waitFor(() =>
      expect(mockReactivateSubscription).toHaveBeenCalledWith('ba_test'),
    )
    expect(mockStartCheckout).toHaveBeenCalledWith('ba_test')
    expect(mockNavigate).not.toHaveBeenCalled()
  })

  it('auto-starts reactivation once when the billing page carries a reactivate intent', async () => {
    mockReactivateSubscription.mockResolvedValue({ needsCheckout: true })
    mockPath.value = '/u/1/billing/ba_test?reactivate=1'

    render(<PlanControls status={5} showSelfService={true} />)

    await waitFor(() =>
      expect(mockReactivateSubscription).toHaveBeenCalledWith('ba_test'),
    )
    expect(mockStartCheckout).toHaveBeenCalledWith('ba_test')
    expect(mockNavigate).toHaveBeenCalledWith({
      path: '/u/1/billing/ba_test',
      replace: true,
    })
  })

  it('uses the panel route query for auto-reactivation in split mode', async () => {
    mockReactivateSubscription.mockResolvedValue({ needsCheckout: true })
    window.location.hash = '#/g/encoded-shell-layout'
    mockPath.value = '/u/1/billing/ba_test?reactivate=1'

    render(<PlanControls status={5} showSelfService={true} />)

    await waitFor(() =>
      expect(mockReactivateSubscription).toHaveBeenCalledWith('ba_test'),
    )
    expect(mockStartCheckout).toHaveBeenCalledWith('ba_test')
    expect(mockNavigate).toHaveBeenCalledWith({
      path: '/u/1/billing/ba_test',
      replace: true,
    })
  })

  it('heads the section and names a failed reactivation before its error', async () => {
    mockReactivateSubscription.mockRejectedValue(new Error('card declined'))

    render(<PlanControls status={5} showSelfService={true} />)
    expect(screen.getByRole('heading', { name: 'Plan' })).toBeDefined()
    fireEvent.click(
      screen.getByRole('button', { name: 'Reactivate subscription' }),
    )

    const alert = await screen.findByRole('alert')
    expect(alert.textContent).toBe(
      "Couldn't reactivate the subscription. card declined.",
    )
  })

  it('names a failed Stripe portal press', async () => {
    mockCreateBillingPortal.mockRejectedValue(new Error('portal unavailable'))

    render(<PlanControls status={2} showSelfService={true} />)
    fireEvent.click(screen.getByRole('button', { name: 'Manage on Stripe' }))

    const alert = await screen.findByTestId('plan-portal-error')
    expect(alert.textContent).toBe("Couldn't open Stripe. portal unavailable.")
  })

  it('says when a scheduled cancellation ends the subscription', () => {
    render(
      <PlanControls
        status={2}
        cancelAt={1735776000000n}
        showSelfService={true}
      />,
    )

    const date = new Date(1735776000000).toLocaleDateString()
    expect(
      screen.getByText(new RegExp(`Your subscription ends on ${date}`)),
    ).toBeDefined()
    expect(
      screen.getByRole('button', { name: 'Keep subscription' }),
    ).toBeDefined()
  })

  it('shows Stripe confirmation progress as a notice with Continue', () => {
    mockCheckout.polling = true
    mockCheckout.showRetry = true

    render(<PlanControls status={5} showSelfService={true} />)

    const notice = screen.getByTestId('plan-reactivation-progress')
    expect(notice.getAttribute('role')).toBe('status')
    expect(notice.textContent).toMatch(/Waiting for Stripe to confirm/)
    expect(
      screen.getByRole('button', { name: 'Continue with Stripe' }),
    ).toBeDefined()
  })
})
