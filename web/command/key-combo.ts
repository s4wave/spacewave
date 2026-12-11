// Key identity for keyboard shortcuts: how a stored shortcut is normalized,
// which shortcuts a key press can mean, what the recorder stores, and how a
// shortcut reads on screen. Every surface that matches or shows a shortcut
// goes through this file, so they cannot disagree.
//
// A stored combo is modifier names and one key joined by "+", such as
// "CmdOrCtrl+Shift+K". The key "+" itself is written "Plus". A normalized
// combo is the lookup form: lowercase, with modifiers in the fixed order
// meta, ctrl, alt, shift, such as "meta+shift+k".

export type KeybindingPlatform = 'mac' | 'other'

export function detectPlatform(): KeybindingPlatform {
  if (typeof navigator !== 'undefined' && navigator.platform.includes('Mac')) {
    return 'mac'
  }
  return 'other'
}

// splitCombo separates the modifiers from the key. A combo that ends in "+"
// names the plus key, which a plain split would lose.
function splitCombo(binding: string): { modifiers: string[]; key: string } {
  let text = binding.trim()
  let key = ''
  if (text === '+' || text.endsWith('++')) {
    key = 'plus'
    text = text.slice(0, -1)
  }
  const parts = text.split('+').flatMap((part) => {
    const trimmed = part.trim()
    return trimmed ? [trimmed] : []
  })
  if (!key) key = parts.pop() ?? ''
  return { modifiers: parts, key }
}

interface Modifiers {
  meta: boolean
  ctrl: boolean
  alt: boolean
  shift: boolean
}

function readModifiers(
  names: readonly string[],
  platform: KeybindingPlatform,
): Modifiers {
  const mods: Modifiers = { meta: false, ctrl: false, alt: false, shift: false }
  for (const name of names) {
    switch (name.toLowerCase()) {
      case 'cmdorctrl':
        if (platform === 'mac') mods.meta = true
        else mods.ctrl = true
        break
      case 'cmd':
      case 'meta':
        mods.meta = true
        break
      case 'ctrl':
      case 'control':
        mods.ctrl = true
        break
      case 'alt':
      case 'option':
        mods.alt = true
        break
      case 'shift':
        mods.shift = true
        break
    }
  }
  return mods
}

function joinNormalized(mods: Modifiers, key: string): string {
  const parts: string[] = []
  if (mods.meta) parts.push('meta')
  if (mods.ctrl) parts.push('ctrl')
  if (mods.alt) parts.push('alt')
  if (mods.shift) parts.push('shift')
  parts.push(key)
  return parts.join('+')
}

const keyAliases: Record<string, string> = {
  ' ': 'space',
  '+': 'plus',
  esc: 'escape',
  return: 'enter',
}

function normalizeKey(key: string): string {
  if (key === ' ') return 'space'
  const lower = key.trim().toLowerCase()
  return keyAliases[lower] ?? lower
}

// normalizeKeyCombo returns the lookup form of a stored combo.
export function normalizeKeyCombo(
  binding: string,
  platform: KeybindingPlatform = detectPlatform(),
): string {
  const { modifiers, key } = splitCombo(binding)
  return joinNormalized(readModifiers(modifiers, platform), normalizeKey(key))
}

export function isModifierKey(event: KeyboardEvent): boolean {
  return (
    event.key === 'Shift' ||
    event.key === 'Control' ||
    event.key === 'Alt' ||
    event.key === 'Meta'
  )
}

// codeKeys names the key at a physical position by what a US keyboard prints
// there. It covers the keys whose printed character changes with the layout
// or with a held modifier.
const codeKeys: Record<string, string> = {
  Minus: '-',
  Equal: '=',
  BracketLeft: '[',
  BracketRight: ']',
  Backslash: '\\',
  Semicolon: ';',
  Quote: "'",
  Comma: ',',
  Period: '.',
  Slash: '/',
  Backquote: '`',
  Space: 'space',
}

function keyFromCode(code: string | undefined): string | undefined {
  if (!code) return undefined
  if (code.startsWith('Key') && code.length === 4) return code[3].toLowerCase()
  if (code.startsWith('Digit') && code.length === 6) return code[5]
  return codeKeys[code]
}

// keysWithoutCharacter are event.key values that say no usable key: a dead
// key waiting for its letter, or a key the browser could not name.
const keysWithoutCharacter = new Set(['Dead', 'Unidentified', 'Process'])

interface KeyKind {
  // named is a key with a word for a name: Enter, ArrowLeft, F2, Space.
  named: boolean
  // alnum is an ASCII letter or digit.
  alnum: boolean
  // punctuation is any other printable ASCII character.
  punctuation: boolean
}

function classifyKey(key: string): KeyKind {
  if (key === ' ') return { named: true, alnum: false, punctuation: false }
  if (key.length > 1) {
    return {
      named: !keysWithoutCharacter.has(key),
      alnum: false,
      punctuation: false,
    }
  }
  const alnum = /^[a-z0-9]$/i.test(key)
  const ascii = key >= '!' && key <= '~'
  return { named: false, alnum, punctuation: ascii && !alnum }
}

function eventModifiers(event: KeyboardEvent): Modifiers {
  return {
    meta: event.metaKey,
    ctrl: event.ctrlKey,
    alt: event.altKey,
    shift: event.shiftKey,
  }
}

/**
 * comboCandidatesFromKeyboardEvent lists the normalized combos a key press
 * can mean, most literal first. The dispatcher runs the first one bound.
 *
 * 1. The character the press produced, with every held modifier.
 * 2. For punctuation typed with Shift, the character alone: "?" matches a
 *    shortcut stored as "?" on any layout, wherever that layout keeps it.
 * 3. The key's physical position, when the press produced no ASCII letter or
 *    digit: Option+K on macOS produces "˚" and a Cyrillic layout produces
 *    "л", and both mean the shortcut stored as K. A press that did produce a
 *    letter or digit never falls back to position, so on AZERTY the A key
 *    cannot fire a shortcut stored as Q.
 */
export function comboCandidatesFromKeyboardEvent(
  event: KeyboardEvent,
): string[] {
  const mods = eventModifiers(event)
  const kind = classifyKey(event.key)
  const candidates: string[] = []
  if (kind.named || kind.alnum || kind.punctuation) {
    candidates.push(joinNormalized(mods, normalizeKey(event.key)))
  }
  if (kind.punctuation && mods.shift) {
    candidates.push(
      joinNormalized({ ...mods, shift: false }, normalizeKey(event.key)),
    )
  }
  if (!kind.named && !kind.alnum) {
    const position = keyFromCode(event.code)
    if (position) candidates.push(joinNormalized(mods, position))
  }
  if (!candidates.length) {
    candidates.push(joinNormalized(mods, normalizeKey(event.key)))
  }
  return [...new Set(candidates)]
}

// comboFromKeyboardEvent returns the most literal combo for a key press.
export function comboFromKeyboardEvent(event: KeyboardEvent): string {
  return comboCandidatesFromKeyboardEvent(event)[0]
}

function displayKeyName(key: string): string {
  if (key === '+') return 'Plus'
  if (key === ' ' || key === 'space') return 'Space'
  if (key.length === 1) return key.toUpperCase()
  return key
}

/**
 * recordedComboFromKeyboardEvent returns the combo the recorder stores for a
 * key press, in the same form the built-in defaults use.
 *
 * The platform's main modifier is stored as CmdOrCtrl, so a shortcut recorded
 * with Cmd on a Mac is Ctrl on the person's other devices. A letter or digit
 * keeps Shift. Punctuation is stored as the character typed, without Shift,
 * so it means the same character on another layout. A press that produced no
 * ASCII character is stored by the key's physical position.
 */
export function recordedComboFromKeyboardEvent(
  event: KeyboardEvent,
  platform: KeybindingPlatform = detectPlatform(),
): string {
  const kind = classifyKey(event.key)
  const parts: string[] = []
  const main = platform === 'mac' ? event.metaKey : event.ctrlKey
  if (main) parts.push('CmdOrCtrl')
  if (platform === 'mac' && event.ctrlKey) parts.push('Ctrl')
  if (platform !== 'mac' && event.metaKey) parts.push('Meta')
  if (event.altKey) parts.push('Alt')
  if (event.shiftKey && !kind.punctuation) parts.push('Shift')
  let key = event.key
  if (!kind.named && !kind.alnum && !kind.punctuation) {
    key = keyFromCode(event.code) ?? event.key
  }
  parts.push(displayKeyName(key))
  return parts.join('+')
}

// heldModifierNames lists the modifiers held during an event, for the
// recorder's live preview, in stored form.
export function heldModifierNames(
  event: KeyboardEvent,
  platform: KeybindingPlatform = detectPlatform(),
): string[] {
  const names: string[] = []
  const main = platform === 'mac' ? event.metaKey : event.ctrlKey
  if (main) names.push('CmdOrCtrl')
  if (platform === 'mac' && event.ctrlKey) names.push('Ctrl')
  if (platform !== 'mac' && event.metaKey) names.push('Meta')
  if (event.altKey) names.push('Alt')
  if (event.shiftKey) names.push('Shift')
  return names
}

const macKeyNames: Record<string, string> = {
  backspace: '⌫',
  delete: '⌦',
  enter: '↩',
}

const keyNames: Record<string, string> = {
  arrowleft: '←',
  arrowup: '↑',
  arrowright: '→',
  arrowdown: '↓',
  escape: 'Esc',
  space: 'Space',
  plus: '+',
  enter: 'Enter',
  tab: 'Tab',
  backspace: 'Backspace',
  delete: 'Delete',
  pageup: 'Page Up',
  pagedown: 'Page Down',
  home: 'Home',
  end: 'End',
}

function keyCapText(key: string, platform: KeybindingPlatform): string {
  const lower = key.toLowerCase()
  if (platform === 'mac' && macKeyNames[lower]) return macKeyNames[lower]
  if (keyNames[lower]) return keyNames[lower]
  if (key.length === 1) return key.toUpperCase()
  if (/^f\d{1,2}$/i.test(key)) return key.toUpperCase()
  return key
}

/**
 * keyCaps returns one label per key of a combo, in the order the platform
 * writes them: "CmdOrCtrl+Shift+K" is ["⇧", "⌘", "K"] on macOS and
 * ["Ctrl", "Shift", "K"] elsewhere. It reads stored and normalized combos.
 */
export function keyCaps(
  combo: string,
  platform: KeybindingPlatform = detectPlatform(),
): string[] {
  const { modifiers, key } = splitCombo(combo)
  const mods = readModifiers(modifiers, platform)
  const caps: string[] = []
  if (platform === 'mac') {
    if (mods.ctrl) caps.push('⌃')
    if (mods.alt) caps.push('⌥')
    if (mods.shift) caps.push('⇧')
    if (mods.meta) caps.push('⌘')
  } else {
    if (mods.ctrl) caps.push('Ctrl')
    if (mods.meta) caps.push('Meta')
    if (mods.alt) caps.push('Alt')
    if (mods.shift) caps.push('Shift')
  }
  if (key) caps.push(keyCapText(key, platform))
  return caps
}

// formatKeyCombo writes one combo as text: "⇧⌘K" on macOS, "Ctrl+Shift+K"
// elsewhere.
export function formatKeyCombo(
  combo: string,
  platform: KeybindingPlatform = detectPlatform(),
): string {
  return keyCaps(combo, platform).join(platform === 'mac' ? '' : '+')
}

// formatKeySteps writes a shortcut of one or more steps as text, with a
// space between the steps of a key sequence.
export function formatKeySteps(
  steps: readonly string[],
  platform: KeybindingPlatform = detectPlatform(),
): string {
  return steps.map((step) => formatKeyCombo(step, platform)).join(' ')
}

// browserReservedCombos are shortcuts a browser tab cannot receive: the
// browser acts on them first. The desktop app receives all of them.
const browserReservedCombos = new Set(
  ['n', 't', 'w', 'q', 'shift+n', 'shift+t', 'shift+w', 'tab', 'shift+tab'].map(
    (key) => `main+${key}`,
  ),
)

// isBrowserReservedCombo reports whether a browser keeps this combo for
// itself, so the shortcut only works in the desktop app.
export function isBrowserReservedCombo(
  combo: string,
  platform: KeybindingPlatform = detectPlatform(),
): boolean {
  const normalized = normalizeKeyCombo(combo, platform)
  const main = platform === 'mac' ? 'meta+' : 'ctrl+'
  if (!normalized.startsWith(main)) return false
  return browserReservedCombos.has(`main+${normalized.slice(main.length)}`)
}
