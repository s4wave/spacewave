import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { DownloadPage } from './DownloadPage.js'

vi.mock('@s4wave/app/landing/LegalFooter.js', () => ({
  LegalFooter: () => <div data-testid="legal-footer" />,
}))

vi.mock('@s4wave/app/landing/useLandingBackNavigation.js', () => ({
  useLandingBackNavigation: () => vi.fn(),
}))

function setUserAgent(userAgent: string) {
  Object.defineProperty(window.navigator, 'userAgent', {
    value: userAgent,
    configurable: true,
  })
}

describe('DownloadPage', () => {
  beforeEach(() => {
    cleanup()
  })

  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
  })

  it('renders sections for macOS, Windows, and Linux', () => {
    setUserAgent('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)')
    render(<DownloadPage />)

    expect(
      screen.getByRole('heading', { level: 2, name: 'macOS' }),
    ).toBeTruthy()
    expect(
      screen.getByRole('heading', { level: 2, name: 'Windows' }),
    ).toBeTruthy()
    expect(
      screen.getByRole('heading', { level: 2, name: 'Linux' }),
    ).toBeTruthy()
  })

  it('reflects a detected macOS platform in the installer primary CTA', () => {
    setUserAgent('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)')
    render(<DownloadPage />)

    const ctas = screen.getAllByRole('link', { name: /Download for macOS/ })
    const installerCta = ctas.find((c) =>
      c.getAttribute('href')?.includes('spacewave-macos-arm64.dmg'),
    )
    expect(installerCta).toBeTruthy()
    expect(installerCta?.getAttribute('target')).toBe('_blank')
    expect(installerCta?.getAttribute('rel')).toBe('noopener noreferrer')
  })

  it('reflects a detected Windows platform in the installer primary CTA', () => {
    setUserAgent('Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36')
    render(<DownloadPage />)

    const ctas = screen.getAllByRole('link', { name: /Download for Windows/ })
    const installerCta = ctas.find(
      (c) =>
        c.getAttribute('href')?.includes('spacewave-windows-amd64.exe') &&
        !c.getAttribute('href')?.includes('cli'),
    )
    expect(installerCta).toBeTruthy()
  })

  it('renders the Spacewave CLI section with a #cli anchor', () => {
    setUserAgent('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)')
    const { container } = render(<DownloadPage />)

    const cliSection = container.querySelector('section#cli')
    expect(cliSection).toBeTruthy()
    expect(
      screen.getByRole('heading', { level: 2, name: 'Spacewave CLI' }),
    ).toBeTruthy()
  })

  it('reflects a detected macOS platform in the CLI primary CTA', () => {
    setUserAgent('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)')
    render(<DownloadPage />)

    const ctas = screen.getAllByRole('link', {
      name: 'Download CLI for macOS (Apple Silicon)',
    })
    const cliCta = ctas.find((c) =>
      c.getAttribute('href')?.includes('spacewave-cli-macos-arm64.zip'),
    )
    expect(cliCta).toBeTruthy()
    expect(cliCta?.getAttribute('target')).toBe('_blank')
    expect(cliCta?.getAttribute('rel')).toBe('noopener noreferrer')
  })

  it('renders a macOS zip-extract instruction in the CLI section', () => {
    setUserAgent('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)')
    render(<DownloadPage />)

    expect(
      screen.getByText(/On a Mac, the command comes in a zip file/),
    ).toBeTruthy()
    expect(
      screen.getByText('Download the zip for your Mac below and open it.'),
    ).toBeTruthy()
    expect(screen.queryByText('spacewave-cli')).toBeNull()
  })

  it('renders a Windows zip-extract instruction in the CLI section', () => {
    setUserAgent('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)')
    render(<DownloadPage />)

    expect(
      screen.getByText(/On Windows, the command comes in a zip file/),
    ).toBeTruthy()
  })

  it('heads each system in the CLI section with a section heading', () => {
    setUserAgent('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)')
    render(<DownloadPage cliOnly />)

    for (const name of ['macOS', 'Windows', 'Linux']) {
      expect(screen.getByRole('heading', { level: 3, name })).toBeTruthy()
    }
  })

  it('says which computers each build is for', () => {
    setUserAgent('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)')
    render(<DownloadPage />)

    expect(screen.getAllByText('For Macs with an M-series chip').length).toBe(2)
    expect(
      screen.getAllByText('For Windows PCs with Snapdragon or other ARM chips')
        .length,
    ).toBe(2)
  })

  it('names the main download without the file type and shows its file', () => {
    setUserAgent('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)')
    render(<DownloadPage />)

    expect(
      screen
        .getByRole('link', { name: 'Download for macOS (Apple Silicon)' })
        .getAttribute('href'),
    ).toContain('spacewave-macos-arm64.dmg')
    expect(screen.getAllByText('spacewave-macos-arm64.dmg').length).toBe(2)
  })

  it('renders a curl one-line install snippet for Unix CLI targets', () => {
    setUserAgent('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)')
    render(<DownloadPage />)

    expect(
      screen.getAllByText(/curl -fsSL .*spacewave-cli-/i).length,
    ).toBeGreaterThan(0)
  })

  it('shows the Windows SmartScreen notice under the Windows installers', () => {
    setUserAgent('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)')
    render(<DownloadPage />)

    expect(
      screen.getByText(/Windows may say it protected your PC/),
    ).toBeTruthy()
    const press = screen.getByRole('button', { name: 'Show steps' })
    expect(press.getAttribute('aria-expanded')).toBe('false')
    expect(screen.getByText('Run anyway').closest('[hidden]')).toBeTruthy()

    fireEvent.click(press)
    expect(
      screen
        .getByRole('button', { name: 'Hide steps' })
        .getAttribute('aria-expanded'),
    ).toBe('true')
    expect(screen.getByText('Run anyway').closest('[hidden]')).toBeNull()
  })

  it('falls back to the pick-a-build message when detection misses', () => {
    setUserAgent('UnknownAgent/1.0')
    render(<DownloadPage />)

    // Installer and CLI sections each fall back independently.
    expect(
      screen.getAllByText(
        "We couldn't tell which computer you're on. Choose a download below.",
      ).length,
    ).toBe(2)
  })
})
