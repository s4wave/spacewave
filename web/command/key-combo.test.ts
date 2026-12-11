import { describe, expect, it } from 'vitest'

import {
  comboCandidatesFromKeyboardEvent,
  formatKeyCombo,
  formatKeySteps,
  isBrowserReservedCombo,
  normalizeKeyCombo,
  recordedComboFromKeyboardEvent,
} from './key-combo.js'

function press(init: KeyboardEventInit): KeyboardEvent {
  return new KeyboardEvent('keydown', init)
}

describe('key-combo', () => {
  it('reads the plus key instead of treating it as a separator', () => {
    expect(normalizeKeyCombo('CmdOrCtrl++', 'mac')).toBe(
      normalizeKeyCombo('CmdOrCtrl+Plus', 'mac'),
    )
    expect(normalizeKeyCombo('+', 'other')).toBe(
      normalizeKeyCombo('Plus', 'other'),
    )
    expect(normalizeKeyCombo('CmdOrCtrl++', 'mac')).not.toBe(
      normalizeKeyCombo('CmdOrCtrl', 'mac'),
    )
  })

  it('maps the main modifier to the platform', () => {
    expect(normalizeKeyCombo('CmdOrCtrl+K', 'mac')).toBe(
      normalizeKeyCombo('Meta+K', 'mac'),
    )
    expect(normalizeKeyCombo('CmdOrCtrl+K', 'other')).toBe(
      normalizeKeyCombo('Ctrl+K', 'other'),
    )
  })

  it('writes shortcuts the way each platform prints them', () => {
    expect(formatKeyCombo('CmdOrCtrl+Shift+P', 'mac')).toBe('⇧⌘P')
    expect(formatKeyCombo('CmdOrCtrl+Shift+P', 'other')).toBe('Ctrl+Shift+P')
    expect(formatKeyCombo('Alt+ArrowLeft', 'mac')).toBe('⌥←')
    expect(formatKeySteps(['Ctrl+Space', 'F', 'O'], 'other')).toBe(
      'Ctrl+Space F O',
    )
  })

  it('matches a shifted punctuation key with or without Shift stored', () => {
    const candidates = comboCandidatesFromKeyboardEvent(
      press({ key: '?', code: 'Slash', shiftKey: true }),
    )
    expect(candidates).toContain(normalizeKeyCombo('?', 'other'))
    expect(candidates).toContain(normalizeKeyCombo('Shift+?', 'other'))
  })

  it('matches by key position only when the press typed no ASCII character', () => {
    const cyrillic = comboCandidatesFromKeyboardEvent(
      press({ key: 'л', code: 'KeyK', ctrlKey: true }),
    )
    expect(cyrillic).toContain(normalizeKeyCombo('Ctrl+K', 'other'))

    const azerty = comboCandidatesFromKeyboardEvent(
      press({ key: 'a', code: 'KeyQ', ctrlKey: true }),
    )
    expect(azerty).toEqual([normalizeKeyCombo('Ctrl+A', 'other')])
  })

  it('records the main modifier as CmdOrCtrl so the shortcut follows the person', () => {
    expect(
      recordedComboFromKeyboardEvent(
        press({ key: 'k', code: 'KeyK', metaKey: true }),
        'mac',
      ),
    ).toBe('CmdOrCtrl+K')
    expect(
      recordedComboFromKeyboardEvent(
        press({ key: 'k', code: 'KeyK', ctrlKey: true }),
        'other',
      ),
    ).toBe('CmdOrCtrl+K')
    expect(
      recordedComboFromKeyboardEvent(
        press({ key: '?', code: 'Slash', shiftKey: true }),
        'other',
      ),
    ).toBe('?')
  })

  it('knows the keys a browser tab never receives', () => {
    expect(isBrowserReservedCombo('CmdOrCtrl+W', 'mac')).toBe(true)
    expect(isBrowserReservedCombo('CmdOrCtrl+Shift+T', 'other')).toBe(true)
    expect(isBrowserReservedCombo('CmdOrCtrl+K', 'mac')).toBe(false)
    expect(isBrowserReservedCombo('W', 'mac')).toBe(false)
  })
})
