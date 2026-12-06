/**
 * Browser E2E tests for web/style/theme/bridge.ts over a real MessageChannel.
 */
import { describe, it, expect, afterEach } from 'vitest'

import { applyThemeSelection } from './theme.js'
import {
  THEME_BRIDGE_MSG_TYPE,
  createThemeHostBridge,
  mountThemeViewerBridge,
} from './bridge.js'

async function waitFor(predicate: () => boolean, timeoutMs = 2000) {
  const start = Date.now()
  while (!predicate()) {
    if (Date.now() - start > timeoutMs) {
      throw new Error('Timed out waiting for ThemeBridge message')
    }
    await new Promise((r) => setTimeout(r, 10))
  }
}

describe('ThemeBridge over MessageChannel', () => {
  afterEach(() => {
    applyThemeSelection({ preset: 'dark', accent: '' })
  })

  it('syncs initial snapshot, live switches, and drops stale revisions', async () => {
    applyThemeSelection({ preset: 'dark', accent: '' })
    const channel = new MessageChannel()
    const viewerRoot = document.createElement('div')
    let revealCount = 0

    const viewer = mountThemeViewerBridge(channel.port2, {
      root: viewerRoot,
      onReveal: () => {
        revealCount += 1
      },
    })
    const detachHost = createThemeHostBridge(channel.port1)

    await waitFor(() => viewer.gate.isRevealed)
    expect(revealCount).toBe(1)
    expect(viewerRoot.getAttribute('data-theme')).toBe('dark')

    // Live switch propagates across the MessageChannel.
    applyThemeSelection({
      preset: 'high-contrast',
      accent: 'oklch(0.75 0.16 287.58)',
    })
    await waitFor(
      () => viewerRoot.getAttribute('data-theme') === 'high-contrast',
    )
    expect(viewerRoot.style.getPropertyValue('--color-brand')).toContain(
      'oklch',
    )
    const latestRev = viewer.gate.revision

    // Stale revision sent directly on port1 is rejected by ThemeRevisionGate.
    channel.port1.postMessage({
      type: THEME_BRIDGE_MSG_TYPE,
      selection: { preset: 'dark', revision: 1 },
    })
    await new Promise((r) => setTimeout(r, 30))
    expect(viewer.gate.revision).toBe(latestRev)
    expect(viewerRoot.getAttribute('data-theme')).toBe('high-contrast')

    detachHost()
    viewer.dispose()
    expect(viewer.gate.isRevealed).toBe(false)
  })
})
