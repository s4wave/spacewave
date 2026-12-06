/**
 * Spacewave ThemeSelection controller and last-writer-wins ThemeRevisionGate.
 *
 * Applies the person's { preset, accent } choice onto document.documentElement
 * (`data-theme` and optional `--color-brand` override), persists it locally
 * for offline boot, rejects invalid patches without touching the DOM, and
 * notifies live subscribers (such as xterm TerminalPane).
 *
 * Conforms to web/style/theme/ThemeLifecycle.tla.
 */

export type ThemePreset = 'dark' | 'high-contrast'

export const THEME_PRESETS: readonly ThemePreset[] = [
  'dark',
  'high-contrast',
] as const

export interface AccentPreset {
  id: string
  label: string
  /** CSS color applied to --color-brand when selected; empty restores preset default. */
  value: string
}

/** Bounded v1 accent overrides chosen for readable contrast on dark canvases. */
export const THEME_ACCENT_PRESETS: readonly AccentPreset[] = [
  { id: 'default', label: 'Spacewave Rose', value: '' },
  { id: 'violet', label: 'Violet', value: 'oklch(0.75 0.16 287.58)' },
  { id: 'emerald', label: 'Emerald', value: 'oklch(0.84 0.18 153.23)' },
  { id: 'amber', label: 'Amber', value: 'oklch(0.84 0.14 70)' },
  { id: 'sky', label: 'Sky', value: 'oklch(0.8 0.14 230)' },
] as const

export interface ThemeSelection {
  preset: ThemePreset
  accent?: string
  revision: number
}

export const THEME_STORAGE_KEY = 'spacewave-theme-selection'

const VALID_PRESETS = new Set<string>(THEME_PRESETS)
const VALID_ACCENT_RE =
  /^(?:oklch\([0-9.%\s/]+\)|rgb\([0-9.,\s/]+\)|#[0-9a-fA-F]{6})$/

export type ThemeChangeListener = (selection: Readonly<ThemeSelection>) => void

const listeners = new Set<ThemeChangeListener>()

let currentSelection: ThemeSelection = {
  preset: 'dark',
  revision: 1,
}

/** validateThemeSelection rejects unknown presets or malformed accent values. */
export function validateThemeSelection(
  candidate: Partial<ThemeSelection> | null | undefined,
): { preset: ThemePreset; accent: string } | null {
  if (!candidate || typeof candidate !== 'object') return null
  if (!candidate.preset || !VALID_PRESETS.has(candidate.preset)) return null
  const accent = candidate.accent ?? ''
  if (typeof accent !== 'string') return null
  if (accent !== '' && !VALID_ACCENT_RE.test(accent.trim())) return null
  return { preset: candidate.preset, accent: accent.trim() }
}

/** getThemeSelection returns the current validated ThemeSelection snapshot. */
export function getThemeSelection(): Readonly<ThemeSelection> {
  return currentSelection
}

/** subscribeThemeSelection registers a listener invoked whenever theme changes. */
export function subscribeThemeSelection(
  listener: ThemeChangeListener,
): () => void {
  listeners.add(listener)
  return () => {
    listeners.delete(listener)
  }
}

/**
 * applyThemeSelection validates, applies to root, persists for offline boot,
 * and notifies subscribers. Returns false without mutating DOM if invalid.
 */
export function applyThemeSelection(
  candidate: { preset: ThemePreset; accent?: string },
  root: HTMLElement | null = typeof document !== 'undefined'
    ? document.documentElement
    : null,
): boolean {
  const valid = validateThemeSelection(candidate)
  if (!valid) return false

  const next: ThemeSelection = {
    preset: valid.preset,
    accent: valid.accent || undefined,
    revision: currentSelection.revision + 1,
  }
  currentSelection = next

  if (root) {
    root.setAttribute('data-theme', next.preset)
    if (next.accent) {
      root.style.setProperty('--color-brand', next.accent)
    } else {
      root.style.removeProperty('--color-brand')
    }
  }

  try {
    if (typeof localStorage !== 'undefined') {
      localStorage.setItem(
        THEME_STORAGE_KEY,
        JSON.stringify({ preset: next.preset, accent: next.accent ?? '' }),
      )
    }
  } catch {
    // Ignore storage quota or private-browsing failures.
  }

  for (const listener of listeners) {
    listener(next)
  }
  return true
}

/** loadThemeSelection restores the persisted ThemeSelection for offline boot. */
export function loadThemeSelection(
  root: HTMLElement | null = typeof document !== 'undefined'
    ? document.documentElement
    : null,
): Readonly<ThemeSelection> {
  try {
    if (typeof localStorage !== 'undefined') {
      const raw = localStorage.getItem(THEME_STORAGE_KEY)
      if (raw) {
        const parsed = JSON.parse(raw) as Partial<ThemeSelection>
        const valid = validateThemeSelection(parsed)
        if (valid) {
          applyThemeSelection(valid, root)
          return currentSelection
        }
      }
    }
  } catch {
    // Fall back to default dark preset on corrupt local storage.
  }
  if (root && !root.getAttribute('data-theme')) {
    root.setAttribute('data-theme', currentSelection.preset)
  }
  return currentSelection
}

/**
 * ThemeRevisionGate implements ThemeLifecycle.tla's last-writer-wins revision
 * gate for bridged viewers (including sandboxed iframes), ensuring out-of-order
 * or stale messages never overwrite a newer applied revision.
 */
export class ThemeRevisionGate {
  private appliedRev = 0
  private revealed = false

  get revision(): number {
    return this.appliedRev
  }

  get isRevealed(): boolean {
    return this.revealed
  }

  /** apply accepts a valid ThemeSelection only if revision > appliedRev. */
  apply(
    msg: ThemeSelection,
    root?: HTMLElement | null,
  ): { applied: boolean; revision: number } {
    const valid = validateThemeSelection(msg)
    if (!valid || !Number.isInteger(msg.revision) || msg.revision <= 0) {
      return { applied: false, revision: this.appliedRev }
    }
    if (msg.revision <= this.appliedRev) {
      return { applied: false, revision: this.appliedRev }
    }
    this.appliedRev = msg.revision
    this.revealed = true
    if (root) {
      root.setAttribute('data-theme', valid.preset)
      if (valid.accent) {
        root.style.setProperty('--color-brand', valid.accent)
      } else {
        root.style.removeProperty('--color-brand')
      }
    }
    return { applied: true, revision: this.appliedRev }
  }

  /** reset clears state when a bridged viewer disconnects before reconnect. */
  reset(): void {
    this.appliedRev = 0
    this.revealed = false
  }
}
