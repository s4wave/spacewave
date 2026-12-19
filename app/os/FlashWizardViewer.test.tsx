import { render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'

import { FlashWizardViewer } from './FlashWizardViewer.js'

vi.mock('@s4wave/web/object/object.js', () => ({
  getObjectKey: () => 'os/releases/garage',
}))

it('keeps a release reference away from device and export writers', () => {
  const applyOps = vi.fn()
  const requestDevice = vi.fn()
  const usb = Object.getOwnPropertyDescriptor(navigator, 'usb')
  Object.defineProperty(navigator, 'usb', {
    configurable: true,
    value: { requestDevice },
  })
  try {
    const props = {
      objectInfo: {},
      worldState: { value: { getEngine: () => ({ applyOps }) } },
    } as unknown as Parameters<typeof FlashWizardViewer>[0]
    render(<FlashWizardViewer {...props} />)
    const message = screen.getByRole('status').textContent
    expect(message).toContain('os/releases/garage')
    expect(message).toContain('No verified disk image')
    expect(screen.queryByRole('button')).toBeNull()
    expect(document.querySelector('input')).toBeNull()
    expect(requestDevice).not.toHaveBeenCalled()
    expect(applyOps).not.toHaveBeenCalled()
  } finally {
    if (usb) Object.defineProperty(navigator, 'usb', usb)
    else Reflect.deleteProperty(navigator, 'usb')
  }
})
