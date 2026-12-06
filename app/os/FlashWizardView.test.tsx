import React from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { FlashWizardView } from './FlashWizardView.js'

describe('FlashWizardView', () => {
  afterEach(() => {
    cleanup()
  })

  it('writes a card with optional Wi-Fi pre-fill and supports .img export', async () => {
    const user = userEvent.setup()
    const onFlash = vi.fn()

    render(
      React.createElement(FlashWizardView, {
        releaseLabel: 'Garage Pi r12',
        grantLabel: 'Reusable fleet grant',
        devices: [{ id: '/dev/disk4', label: 'Generic SD Card (32 GB)' }],
        state: { kind: 'idle' },
        onFlash,
      }),
    )

    await user.click(screen.getByText(/pre-fill wi-fi credentials/i))
    const writeBtn = screen.getByRole('button', { name: 'Write card' })
    expect(writeBtn.hasAttribute('disabled')).toBe(true)

    await user.type(screen.getByLabelText('Wi-Fi SSID'), 'GarageWiFi')
    await user.type(screen.getByLabelText('Wi-Fi passphrase'), 'secret-pass')
    expect(writeBtn.hasAttribute('disabled')).toBe(false)

    await user.click(writeBtn)
    expect(onFlash).toHaveBeenCalledWith({
      mode: 'card',
      targetDevice: '/dev/disk4',
      wifi: { ssid: 'GarageWiFi', passphrase: 'secret-pass' },
    })

    await user.click(screen.getByRole('button', { name: /export \.img file/i }))
    await user.click(screen.getByRole('button', { name: 'Export .img' }))
    expect(onFlash).toHaveBeenLastCalledWith({
      mode: 'image-file',
      targetDevice: undefined,
      wifi: { ssid: 'GarageWiFi', passphrase: 'secret-pass' },
    })
  })

  it('offers browser WebUSB flashing when supported', async () => {
    const user = userEvent.setup()
    const onFlash = vi.fn()

    render(
      React.createElement(FlashWizardView, {
        releaseLabel: 'Garage Pi r12',
        grantLabel: 'Reusable fleet grant',
        devices: [],
        webusbSupported: true,
        state: { kind: 'idle' },
        onFlash,
      }),
    )

    await user.click(screen.getByRole('button', { name: /flash via webusb/i }))
    await user.click(
      screen.getByRole('button', { name: 'Select USB card & flash' }),
    )
    expect(onFlash).toHaveBeenCalledWith({
      mode: 'webusb',
      targetDevice: undefined,
      wifi: undefined,
    })
  })
})
