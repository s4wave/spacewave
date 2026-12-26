import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

const start = vi.hoisted(() => vi.fn())
const stop = vi.hoisted(() => vi.fn(() => Promise.resolve()))

vi.mock('html5-qrcode', () => ({
  Html5Qrcode: class {
    start = start
    stop = stop
  },
}))

import { QRScannerModal } from './QRScannerModal.js'

function renderScanner(onDecoded: (decoded: string) => boolean = () => true) {
  return render(
    <QRScannerModal
      title="Scan QR code"
      hint="Point your camera at the code."
      containerId="scanner"
      qrboxSize={200}
      onDecoded={onDecoded}
      onClose={vi.fn()}
    />,
  )
}

describe('QRScannerModal', () => {
  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
  })

  it('says how to go on when the camera cannot open', async () => {
    start.mockRejectedValue(new Error('NotAllowedError'))
    renderScanner()

    const alert = await screen.findByRole('alert')
    expect(alert.textContent).toContain('Allow camera access')
    expect(alert.textContent).toContain('paste the code')
    expect(screen.queryByText('Point your camera at the code.')).toBeNull()
    expect(screen.getByRole('button', { name: 'Close' })).toBeDefined()
  })

  it('stops a camera that opens after the dialog closed', async () => {
    const opened = Promise.withResolvers<null>()
    start.mockReturnValue(opened.promise)
    const { unmount } = renderScanner()
    unmount()
    stop.mockClear()

    opened.resolve(null)
    await vi.waitFor(() => expect(stop).toHaveBeenCalledOnce())
  })

  it('ignores a code the camera reads after the dialog closed', () => {
    start.mockResolvedValue(null)
    const onDecoded = vi.fn(() => true)
    const { unmount } = renderScanner(onDecoded)
    const decode = start.mock.calls[0][2] as (decoded: string) => void
    unmount()

    decode('late-offer')
    expect(onDecoded).not.toHaveBeenCalled()
  })

  it('hands over one accepted code, after any it refused', () => {
    start.mockResolvedValue(null)
    const onDecoded = vi.fn((decoded: string) => decoded === 'offer')
    renderScanner(onDecoded)
    const decode = start.mock.calls[0][2] as (decoded: string) => void

    decode('a menu')
    decode('offer')
    decode('offer')
    expect(onDecoded.mock.calls).toEqual([['a menu'], ['offer']])
    expect(stop).toHaveBeenCalledOnce()
  })
})
