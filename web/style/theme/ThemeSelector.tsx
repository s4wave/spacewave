import { useSyncExternalStore } from 'react'

import { Button } from '@s4wave/web/ui/button.js'

import {
  THEME_ACCENT_PRESETS,
  applyThemeSelection,
  getThemeSelection,
  subscribeThemeSelection,
  type ThemePreset,
} from './theme.js'

/**
 * ThemeSelector provides preset (dark, high-contrast) and bounded accent
 * selection controls backed by ThemeSelection.
 */
export function ThemeSelector() {
  const selection = useSyncExternalStore(
    subscribeThemeSelection,
    getThemeSelection,
    getThemeSelection,
  )

  const handlePreset = (preset: ThemePreset) => {
    applyThemeSelection({ preset, accent: selection.accent })
  }

  const handleAccent = (accent: string) => {
    applyThemeSelection({ preset: selection.preset, accent })
  }

  return (
    <div className="flex flex-col gap-3" data-testid="theme-selector">
      <div
        className="flex items-center gap-2"
        role="group"
        aria-label="Theme preset"
      >
        <Button
          type="button"
          size="sm"
          variant={selection.preset === 'dark' ? 'brandSoft' : 'outline'}
          onClick={() => handlePreset('dark')}
          data-testid="theme-preset-dark"
        >
          Dark
        </Button>
        <Button
          type="button"
          size="sm"
          variant={
            selection.preset === 'high-contrast' ? 'brandSoft' : 'outline'
          }
          onClick={() => handlePreset('high-contrast')}
          data-testid="theme-preset-high-contrast"
        >
          High Contrast
        </Button>
      </div>

      <div
        className="flex flex-wrap items-center gap-1.5"
        role="group"
        aria-label="Accent color"
      >
        {THEME_ACCENT_PRESETS.map((accent) => {
          const active = (selection.accent ?? '') === accent.value
          return (
            <Button
              key={accent.id}
              type="button"
              size="xs"
              variant={active ? 'brandSoft' : 'quiet'}
              onClick={() => handleAccent(accent.value)}
              data-testid={`theme-accent-${accent.id}`}
            >
              {accent.label}
            </Button>
          )
        })}
      </div>
    </div>
  )
}
