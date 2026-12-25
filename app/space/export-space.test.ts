import { afterEach, describe, expect, it, vi } from 'vitest'

import { exportSpace } from './export-space.js'

const h = vi.hoisted(() => ({
  downloadURL: vi.fn((_url: string): Promise<void> => Promise.resolve()),
  toast: { loading: vi.fn(() => 7), success: vi.fn(), error: vi.fn() },
}))

vi.mock('@s4wave/web/download.js', () => ({ downloadURL: h.downloadURL }))
vi.mock('@s4wave/web/ui/toast.js', () => ({ toast: h.toast }))

describe('exportSpace', () => {
  afterEach(() => vi.clearAllMocks())

  it('replaces the progress toast with the outcome', async () => {
    await exportSpace('Trip', '/export')
    expect(h.toast.loading).toHaveBeenCalledWith(
      'Exporting Trip',
      expect.anything(),
    )
    expect(h.toast.success).toHaveBeenCalledWith(
      'Exported Trip',
      expect.objectContaining({ id: 7 }),
    )
  })

  it('does not expose rejected export payloads in the error toast', async () => {
    h.downloadURL.mockRejectedValueOnce('[{"id":"unixfs-demo"}]')
    await exportSpace('Trip', '/export')
    expect(h.toast.success).not.toHaveBeenCalled()
    expect(h.toast.error).toHaveBeenCalledWith('Export failed', {
      id: 7,
      description: 'Space export could not be prepared.',
    })
  })
})
