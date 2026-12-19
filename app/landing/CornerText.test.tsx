import { cleanup, render } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { RouterProvider } from '@s4wave/web/router/router.js'

const platform = vi.hoisted(() => ({ isDesktop: false, isMac: false }))

vi.mock('@aptre/bldr', () => ({
  get isDesktop() {
    return platform.isDesktop
  },
  get isMac() {
    return platform.isMac
  },
}))

import { CornerText } from './CornerText.js'

describe('CornerText', () => {
  afterEach(() => {
    cleanup()
    platform.isDesktop = false
    platform.isMac = false
  })

  it('disables pointer events and focus on links while hidden', () => {
    // Render CornerText hidden over a desktop body portal.
    platform.isDesktop = true
    render(
      <RouterProvider path="/" onNavigate={() => {}}>
        <CornerText show={false} />
      </RouterProvider>,
    )

    // Hidden corner links must stay pointer-events-none and unfocusable so
    // they cannot intercept clicks over the bottom status bar.
    const links = document.body.querySelectorAll('a')
    expect(links.length).toBe(2)
    for (const link of links) {
      expect(link.className).toContain('pointer-events-none')
      expect(link.className).not.toContain('pointer-events-auto')
      expect(link.getAttribute('tabindex')).toBe('-1')
      expect(link.getAttribute('aria-hidden')).toBe('true')
    }
  })

  it('enables pointer events and focus on links while shown', () => {
    // Render CornerText visible over a desktop body portal.
    platform.isDesktop = true
    render(
      <RouterProvider path="/" onNavigate={() => {}}>
        <CornerText show />
      </RouterProvider>,
    )

    // Visible corner links remain clickable and keyboard reachable.
    const links = document.body.querySelectorAll('a')
    expect(links.length).toBe(2)
    for (const link of links) {
      expect(link.className).toContain('pointer-events-auto')
      expect(link.className).not.toContain('pointer-events-none')
      expect(link.getAttribute('tabindex')).toBeNull()
      expect(link.getAttribute('aria-hidden')).toBeNull()
    }
  })
})
