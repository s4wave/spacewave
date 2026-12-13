import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { UsageBars } from './UsageBars.js'

const mockSpendingError = vi.hoisted(() => ({
  value: null as string | null,
}))
const mockBillingState = vi.hoisted(() => ({
  selfServiceAllowed: false,
  response: {
    usage: {
      storageBytes: 80 * 2 ** 30,
      storageBaselineBytes: 100 * 2 ** 30,
      writeOps: 42_500n,
      readOps: 225_000n,
      overageLimitCents: 1000,
      monthlyPriceCents: 900,
      storageMicrodollarsPerGibMonth: 30_000,
      offerVersion: 'cloud-monthly-v3',
      policyVersion: '2026-10-02',
      accruedOverageMicrodollars: 2_000_000n,
      currentPeriodStart: 1_800_000_000_000n,
      currentPeriodEnd: 1_802_592_000_000n,
    } as Record<string, unknown> & {
      storageBytes: number
      accruedOverageMicrodollars: bigint
      usageMeteredThroughAt?: bigint
    },
  },
}))

vi.mock('./billing-state-context.js', () => ({
  useBillingStateContext: () => mockBillingState,
}))
vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  SessionContext: { useContext: () => ({ value: null }) },
}))
vi.mock('./useSpendingLimit.js', async (importOriginal) => {
  const mod = await importOriginal<typeof import('./useSpendingLimit.js')>()
  return {
    useSpendingLimit: (usage: Parameters<typeof mod.useSpendingLimit>[0]) => ({
      ...mod.useSpendingLimit(usage),
      error: mockSpendingError.value,
    }),
  }
})

afterEach(cleanup)

describe('UsageBars', () => {
  it('shows accrued charges, available budget, and the subscription reset date', () => {
    render(<UsageBars />)
    expect(screen.getByText('Spent so far').nextSibling?.textContent).toBe(
      '$2.00',
    )
    expect(screen.getByText('Left to spend').nextSibling?.textContent).toBe(
      '$8.00',
    )
    expect(screen.getByText("Most you'll pay").nextSibling?.textContent).toBe(
      '$19.00before tax',
    )
    expect(screen.getByText(/Spending resets/)).toBeDefined()
    expect(
      screen.getByText(/\$10.00 monthly limit · \$0.03 per GiB-month/),
    ).toBeDefined()
    expect(screen.getByText(/Reads and writes are not billed/)).toBeDefined()
  })

  it('shows unbilled operation counts and the included storage alert', () => {
    render(<UsageBars />)
    expect(screen.getByText('Writes 42.5K')).toBeDefined()
    expect(screen.getByText('Reads 225.0K')).toBeDefined()
    expect(screen.getByTestId('usage-storage-alert').textContent).toBe(
      "You've used 80% of your included storage.",
    )
  })

  it('draws the storage meter with its readable value', () => {
    render(<UsageBars />)
    const meter = screen.getByRole('meter', { name: 'Storage' })
    expect(meter.getAttribute('aria-valuetext')).toMatch(/ of /)
    expect(screen.getByRole('heading', { name: 'Usage' })).toBeDefined()
  })

  it('says when usage was last counted in local time, not raw UTC', () => {
    mockBillingState.response.usage.usageMeteredThroughAt = 1_800_000_000_000n
    try {
      render(<UsageBars />)
      const line = screen.getByText(/^Updated through /)
      expect(line.textContent).not.toMatch(/UTC/)
    } finally {
      delete mockBillingState.response.usage.usageMeteredThroughAt
    }
  })

  it('names a failed limit change and shows paused uploads as a notice', () => {
    mockBillingState.response.usage.storageBytes = 110 * 2 ** 30
    mockBillingState.response.usage.accruedOverageMicrodollars = 10_000_000n
    mockSpendingError.value = 'card declined'
    try {
      render(<UsageBars />)
      expect(screen.getByTestId('usage-storage-alert').textContent).toBe(
        "You've used all of your included storage.",
      )
      expect(screen.getByTestId('usage-uploads-paused').textContent).toMatch(
        /^Uploads are paused because you reached your extra storage limit\./,
      )
      expect(screen.getByRole('alert').textContent).toBe(
        "Couldn't change the limit. card declined.",
      )
    } finally {
      mockBillingState.response.usage.storageBytes = 80 * 2 ** 30
      mockBillingState.response.usage.accruedOverageMicrodollars = 2_000_000n
      mockSpendingError.value = null
    }
  })
})
