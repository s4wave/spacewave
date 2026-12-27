import { act, cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { UnixFSOfflineNote } from './UnixFSOfflineNote.js'

// setOnline moves the browser's connection and announces it, as a browser does.
function setOnline(online: boolean) {
  vi.spyOn(navigator, 'onLine', 'get').mockReturnValue(online)
  act(() => {
    window.dispatchEvent(new Event(online ? 'online' : 'offline'))
  })
}

describe('UnixFSOfflineNote', () => {
  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
  })

  it('shows only while the browser has no connection', () => {
    render(<UnixFSOfflineNote />)
    expect(screen.queryByTestId('unixfs-offline')).toBeNull()

    setOnline(false)
    expect(screen.getByRole('status').textContent).toBe(
      'You’re offline. Spacewave can open only files already on this device.',
    )

    setOnline(true)
    expect(screen.queryByTestId('unixfs-offline')).toBeNull()
  })
})
