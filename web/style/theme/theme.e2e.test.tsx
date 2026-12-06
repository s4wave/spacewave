/**
 * Browser E2E tests for Phase 4 ThemeSelection, presets, ThemeSelector,
 * ThemeRevisionGate (ThemeLifecycle.tla), and live terminalTheme refresh.
 */
import { describe, it, expect, afterEach } from 'vitest'
import { page, userEvent } from 'vitest/browser'
import { render, cleanup } from 'vitest-browser-react'

import { resolveTerminalTheme } from '@s4wave/app/terminal/terminalTheme.js'

import {
  THEME_STORAGE_KEY,
  ThemeRevisionGate,
  applyThemeSelection,
  loadThemeSelection,
  validateThemeSelection,
} from './theme.js'
import { ThemeSelector } from './ThemeSelector.js'

describe('ThemeSelection and ThemeSelector', () => {
  afterEach(async () => {
    await cleanup()
    applyThemeSelection({ preset: 'dark', accent: '' })
    localStorage.removeItem(THEME_STORAGE_KEY)
  })

  it('switches presets and accent live via ThemeSelector, updates xterm theme, and persists offline', async () => {
    await render(<ThemeSelector />)

    const darkBg = resolveTerminalTheme(document.documentElement).theme
      .background

    await userEvent.click(page.getByTestId('theme-preset-high-contrast'))
    expect(document.documentElement.getAttribute('data-theme')).toBe(
      'high-contrast',
    )
    const hcBg = resolveTerminalTheme(document.documentElement).theme.background
    expect(hcBg).not.toBe(darkBg)

    await userEvent.click(page.getByTestId('theme-accent-violet'))
    expect(
      document.documentElement.style.getPropertyValue('--color-brand'),
    ).toContain('oklch')

    // Offline reload restores persisted selection.
    document.documentElement.removeAttribute('data-theme')
    document.documentElement.style.removeProperty('--color-brand')
    const restored = loadThemeSelection()
    expect(restored.preset).toBe('high-contrast')
    expect(document.documentElement.getAttribute('data-theme')).toBe(
      'high-contrast',
    )
  })

  it('rejects malformed theme patches without mutating DOM', () => {
    applyThemeSelection({ preset: 'dark', accent: '' })
    expect(
      validateThemeSelection({
        preset: 'invalid' as 'dark',
        accent: '',
      }),
    ).toBeNull()
    expect(
      applyThemeSelection({
        preset: 'dark',
        accent: 'javascript:alert(1)',
      }),
    ).toBe(false)
    expect(document.documentElement.getAttribute('data-theme')).toBe('dark')
    expect(
      document.documentElement.style.getPropertyValue('--color-brand'),
    ).toBe('')
  })

  it('enforces last-writer-wins revision gating across out-of-order updates and reconnects', () => {
    const gate = new ThemeRevisionGate()
    const target = document.createElement('div')
    expect(gate.isRevealed).toBe(false)

    // Revision 2 arrives before revision 1 (out-of-order handshake).
    expect(
      gate.apply({ preset: 'high-contrast', revision: 2 }, target).applied,
    ).toBe(true)
    expect(gate.isRevealed).toBe(true)
    expect(target.getAttribute('data-theme')).toBe('high-contrast')

    // Stale revision 1 is dropped.
    expect(gate.apply({ preset: 'dark', revision: 1 }, target).applied).toBe(
      false,
    )
    expect(target.getAttribute('data-theme')).toBe('high-contrast')

    // Reconnect resets and accepts fresh snapshot.
    gate.reset()
    expect(gate.isRevealed).toBe(false)
    expect(gate.apply({ preset: 'dark', revision: 3 }, target).applied).toBe(
      true,
    )
    expect(target.getAttribute('data-theme')).toBe('dark')
  })
})
