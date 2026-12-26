import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  NearbyTransportUnavailableReason,
  PairingStatus,
} from '@s4wave/sdk/session/session.pb.js'

const mockNavigate = vi.hoisted(() => vi.fn())
const mockUseSessionInfo = vi.hoisted(() => vi.fn())
const mockUsePromise = vi.hoisted(() => vi.fn())
const mockUseResourceValue = vi.hoisted(() => vi.fn())

vi.mock('@aptre/bldr', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@aptre/bldr')>()),
  isDesktop: true,
}))

vi.mock('@s4wave/web/ui/toast.js', () => ({
  toast: { error: vi.fn(), success: vi.fn() },
}))

vi.mock('@s4wave/web/router/router-context.js', () => ({
  useNavigate: vi.fn(() => mockNavigate),
  useParentPaths: vi.fn(() => ['/setup']),
  usePath: vi.fn(() => '/setup/link-device'),
}))

vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  SessionContext: { useContext: vi.fn(() => ({ value: null })) },
}))

vi.mock('@aptre/bldr-sdk/hooks/useResource.js', async (importOriginal) => ({
  ...(await importOriginal<
    typeof import('@aptre/bldr-sdk/hooks/useResource.js')
  >()),
  useResourceValue: mockUseResourceValue,
}))

vi.mock('@s4wave/web/hooks/usePromise.js', () => ({
  usePromise: mockUsePromise,
}))

vi.mock('@s4wave/web/hooks/useSessionInfo.js', () => ({
  useSessionInfo: mockUseSessionInfo,
}))

vi.mock(
  '@s4wave/app/session/setup/local-session-onboarding-context.js',
  () => ({
    useOptionalLocalSessionOnboardingContext: vi.fn(() => ({
      markProviderChoiceComplete: vi.fn(),
    })),
  }),
)

vi.mock('./SetupPageLayout.js', () => ({
  SetupPageLayout: ({
    children,
    title,
    showHeader = true,
  }: {
    children: React.ReactNode
    title: string
    showHeader?: boolean
  }) => (
    <div>
      {showHeader && <h1>{title}</h1>}
      {children}
    </div>
  ),
}))

import { asyncValues } from '@s4wave/web/test/async-values.js'

import { LinkDeviceWizard } from './LinkDeviceWizard.js'

describe('LinkDeviceWizard', () => {
  beforeEach(() => {
    mockNavigate.mockClear()
    mockUseSessionInfo.mockReset()
    mockUsePromise.mockReset()
    mockUseResourceValue.mockReset()
    mockUseSessionInfo.mockReturnValue({
      error: null,
      loading: false,
      providerId: 'local',
    })
    mockUsePromise.mockReturnValue({
      data: null,
      loading: false,
      error: null,
    })
    mockUseResourceValue.mockReturnValue(null)
  })

  afterEach(() => {
    cleanup()
  })

  it('renders relay and direct pairing options for spacewave providers', () => {
    mockUseSessionInfo.mockReturnValue({
      error: null,
      loading: false,
      providerId: 'spacewave',
    })

    render(<LinkDeviceWizard />)

    expect(screen.getByText('Generate code for another device')).toBeDefined()
    expect(screen.getByText('Enter a device pairing code')).toBeDefined()
    expect(screen.getByText('Show QR code')).toBeDefined()
    expect(screen.getByText('Scan QR code')).toBeDefined()
  })

  it('groups options by which device shows the code and renames the direct QR paths', () => {
    render(<LinkDeviceWizard />)

    expect(screen.getByText('Code on this device')).toBeDefined()
    expect(screen.getByText('Code on your other device')).toBeDefined()
    expect(screen.getByText('Show QR code')).toBeDefined()
    expect(screen.getByText('Scan QR code')).toBeDefined()
    expect(screen.queryByText('Direct connection (show QR)')).toBeNull()
    expect(screen.queryByText('Direct connection (scan QR)')).toBeNull()
  })

  it('marks the generate-code path as the recommended default', () => {
    render(<LinkDeviceWizard />)

    const recommended = screen.getByText('Recommended')
    const option = recommended.closest('button')
    expect(option).not.toBeNull()
    expect(option?.textContent).toContain('Generate code for another device')
  })
  it('gives the pairing-code entry screen a descriptive heading', () => {
    render(<LinkDeviceWizard />)

    fireEvent.click(screen.getByText('Enter a device pairing code'))

    expect(
      screen.getByRole('heading', { name: 'Pair another device' }),
    ).toBeDefined()
  })

  it('maps a local relay not-found error in the EnterCodeStep submit path', async () => {
    const session = {
      completePairing: vi
        .fn()
        .mockRejectedValue(
          new Error(
            'pairing relay returned 404: {"code":"not_found","message":"Pairing code not found or expired"}',
          ),
        ),
    }
    mockUseResourceValue.mockReturnValue(session)

    render(<LinkDeviceWizard />)
    fireEvent.click(screen.getByText('Enter a device pairing code'))
    fireEvent.change(screen.getByPlaceholderText('XXXX XXXX'), {
      target: { value: 'ABCD1234' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Connect' }))

    expect(
      await screen.findByText(
        'That pairing code was not found or has expired. Check the code and try again.',
      ),
    ).toBeDefined()
    expect(screen.queryByText(/pairing relay returned/i)).toBeNull()
  })

  it('starts watching pairing status after the generated code resolves', async () => {
    const watchPairingStatus = vi.fn(async function* () {})
    const session = {
      generatePairingCode: vi.fn(),
      watchPairingStatus,
    }
    let code: string | null = null
    mockUseResourceValue.mockReturnValue(session)
    mockUsePromise.mockImplementation(() => ({
      data: code,
      loading: false,
      error: null,
    }))

    const { rerender } = render(<LinkDeviceWizard />)
    fireEvent.click(screen.getByText('Generate code for another device'))
    expect(watchPairingStatus).not.toHaveBeenCalled()

    code = 'ABCD1234'
    rerender(<LinkDeviceWizard />)

    await waitFor(() => {
      expect(watchPairingStatus).toHaveBeenCalledTimes(1)
    })
    expect(screen.queryByText('Continue')).toBeNull()
  })

  it('shows runtime-aware code copy without telling a desktop user to open the desktop app', async () => {
    const watchPairingStatus = vi.fn(async function* () {})
    const session = {
      generatePairingCode: vi.fn(),
      watchPairingStatus,
    }
    let code: string | null = null
    mockUseResourceValue.mockReturnValue(session)
    mockUsePromise.mockImplementation(() => ({
      data: code,
      loading: false,
      error: null,
    }))

    const { rerender } = render(<LinkDeviceWizard />)
    fireEvent.click(screen.getByText('Generate code for another device'))

    code = 'ABCD1234'
    rerender(<LinkDeviceWizard />)

    await waitFor(() => {
      expect(
        screen.getByText('Enter this code on your other device'),
      ).toBeDefined()
    })
    expect(screen.queryByText(/open the .*desktop app/i)).toBeNull()
    // The code renders as a grouped copyable chip.
    const codeButton = screen.getByRole('button', {
      name: 'Copy pairing code',
    })
    expect(codeButton.textContent).toContain('ABCD 1234')
    expect(screen.queryByTitle('Copy to clipboard')).toBeNull()
    expect(
      screen.getByRole('heading', {
        level: 2,
        name: 'Enter this code on your other device',
      }),
    ).toBeDefined()
    expect(
      screen.queryByRole('heading', { level: 1, name: 'Link a device' }),
    ).toBeNull()
    let card: HTMLElement | null = codeButton
    while (
      card &&
      !card.className.toString().includes('border-foreground/20')
    ) {
      card = card.parentElement
    }
    expect(card).not.toBeNull()
    const generateButton = screen.getByRole('button', {
      name: 'Generate new code',
    })
    const waitingMessage = screen.getByText('Waiting for connection…')
    // The actions close the card, below what the person waits for.
    expect(
      waitingMessage.compareDocumentPosition(generateButton) &
        Node.DOCUMENT_POSITION_FOLLOWING,
    ).not.toBe(0)
  })

  it('drops the code instructions when no code could be made', () => {
    mockUseResourceValue.mockReturnValue({ generatePairingCode: vi.fn() })
    mockUsePromise.mockReturnValue({
      data: null,
      loading: false,
      error: new Error('Failed to fetch'),
    })

    render(<LinkDeviceWizard />)
    fireEvent.click(screen.getByText('Generate code for another device'))

    expect(screen.getByRole('alert').textContent).toContain(
      'Could not reach the pairing service.',
    )
    expect(
      screen.queryByText('Enter this code on your other device'),
    ).toBeNull()
    expect(
      screen.getByRole('button', { name: 'Generate new code' }),
    ).toBeDefined()
  })

  it('surfaces PAIRING_FAILED from the VerifyStep status watch', async () => {
    const session = {
      createLocalPairingOffer: vi.fn(() =>
        Promise.resolve({ offerPayload: 'offer-payload' }),
      ),
      acceptLocalPairingAnswer: vi.fn(() =>
        Promise.resolve({ remotePeerId: 'remote-peer' }),
      ),
      watchPairingStatus: vi.fn(() =>
        asyncValues({
          status: PairingStatus.PairingStatus_FAILED,
          errorMessage: 'unsupported cross-NAT topology',
        }),
      ),
    }
    mockUseResourceValue.mockReturnValue(session)

    render(<LinkDeviceWizard />)
    fireEvent.click(screen.getByText('Show QR code'))
    const answerInput = await screen.findByPlaceholderText(
      'Paste the response…',
    )
    fireEvent.change(answerInput, { target: { value: 'answer-payload' } })
    fireEvent.click(screen.getByRole('button', { name: 'Connect' }))

    expect(await screen.findByText('Pairing failed')).toBeDefined()
    expect(screen.getByText('unsupported cross-NAT topology')).toBeDefined()
    expect(screen.queryByText('Waiting for other device')).toBeNull()
  })

  it('offers Pair nearby beside the relay code on a Wi-Fi Aware host', () => {
    mockUseSessionInfo.mockReturnValue({
      error: null,
      loading: false,
      providerId: 'local',
      sessionInfo: { nearbyTransport: { available: true } },
    })

    render(<LinkDeviceWizard />)
    expect(screen.queryByLabelText('Pair nearby unavailable')).toBeNull()
    fireEvent.click(screen.getByText('Pair nearby'))

    expect(screen.getByRole('button', { name: 'Join nearby' })).toBeDefined()
    expect(
      screen.getByRole('button', { name: 'Share this account' }),
    ).toBeDefined()
  })

  it('explains why Pair nearby is unavailable on a Mac', () => {
    mockUseSessionInfo.mockReturnValue({
      error: null,
      loading: false,
      providerId: 'local',
      sessionInfo: {
        nearbyTransport: {
          available: false,
          unavailableReason: NearbyTransportUnavailableReason.UNSUPPORTED_MACOS,
        },
      },
    })

    render(<LinkDeviceWizard />)
    const note = screen.getByRole('note', { name: 'Pair nearby unavailable' })
    expect(note.textContent).toContain('not supported on macOS')
    expect(screen.queryByText('Pair nearby')).toBeNull()
    expect(screen.getByText('Generate code for another device')).toBeDefined()
  })

  it('explains why Pair nearby is unavailable in a browser', () => {
    mockUseSessionInfo.mockReturnValue({
      error: null,
      loading: false,
      providerId: 'local',
      sessionInfo: {
        nearbyTransport: {
          available: false,
          unavailableReason:
            NearbyTransportUnavailableReason.UNSUPPORTED_BROWSER,
          unavailableMessage: 'Browsers cannot use Wi-Fi Aware.',
        },
      },
    })

    render(<LinkDeviceWizard />)
    const note = screen.getByRole('note', { name: 'Pair nearby unavailable' })
    expect(note.textContent).toContain('Browsers cannot use Wi-Fi Aware.')
  })
})
