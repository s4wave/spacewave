/* oxlint-disable shadcn/no-unknown-classes -- fixture injects synthetic stylesheets */
/**
 * Browser E2E fixture for Spacewave's 5-layer CSS CascadeContract.
 *
 * Verifies in Chromium and WebKit that:
 * 1. Restating Tailwind v4's built-in 5 layers
 *    (`@layer properties, theme, base, components, utilities;`) keeps
 *    precedence invariant regardless of whether a plugin sheet or host sheet
 *    loads first.
 * 2. Live `[data-theme]` switching updates `--color-*` and `--sw-*` tokens
 *    immediately without breaking layered primitives.
 * 3. Utility-only `@scope ([data-plugin="..."])` isolates plugin utilities to
 *    the plugin root and its portaled elements without leaking to host chrome.
 * 4. Layered CSS Modules (`@layer components`) remain overridable by
 *    `@layer utilities`, while unlayered third-party skins stay isolated to
 *    their own widget class.
 * 5. Primitives using local state custom properties (`--btn-bg`,
 *    `--btn-bg-hover`) preserve `:hover` and `:focus-visible` when callers
 *    override base visual properties from `@layer utilities`.
 */
import { describe, it, expect, afterEach } from 'vitest'
import { page, userEvent } from 'vitest/browser'
import { render, cleanup } from 'vitest-browser-react'

const CASCADE_HEADER = '@layer properties, theme, base, components, utilities;'

const HOST_SHEET = `
${CASCADE_HEADER}

@layer theme {
  :root,
  [data-theme='dark'] {
    --cc-background: rgb(29, 27, 27);
    --cc-surface: rgb(26, 24, 24);
    --cc-brand: rgb(255, 158, 165);
    --cc-hover: rgb(42, 40, 40);
    --cc-sw-surface: var(--cc-surface);
    --cc-sw-brand: var(--cc-brand);
    --cc-sw-hover: var(--cc-hover);
  }

  @media (color-gamut: p3) {
    :root {
      --cc-brand: rgb(255, 158, 165);
    }
  }

  [data-theme='high-contrast'] {
    --cc-background: rgb(0, 0, 0);
    --cc-surface: rgb(12, 12, 12);
    --cc-brand: rgb(255, 220, 120);
    --cc-hover: rgb(60, 60, 60);
    --cc-sw-surface: var(--cc-surface);
    --cc-sw-brand: var(--cc-brand);
    --cc-sw-hover: var(--cc-hover);
  }
}

@layer base {
  button.cc-button {
    background-color: transparent;
    border-width: 0;
  }
}

@layer components {
  .cc-button {
    --btn-bg: var(--cc-sw-surface, rgb(26, 24, 24));
    --btn-bg-hover: var(--cc-sw-hover, rgb(42, 40, 40));
    --btn-border: var(--cc-sw-brand, rgb(255, 158, 165));
    background-color: var(--btn-bg);
    border: 1px solid var(--btn-border);
    padding: 8px 16px;
    color: rgb(255, 255, 255);
  }

  .cc-button:hover {
    background-color: var(--btn-bg-hover);
  }

  .cc-button:focus-visible {
    outline: 2px solid var(--cc-sw-brand);
  }
}

@layer utilities {
  .cc-pad-tight {
    padding: 4px 8px;
  }

  .cc-btn-bg-override {
    --btn-bg: rgb(10, 20, 30);
  }

  .cc-module-override {
    border-radius: 12px;
  }
}
`

const GLADOS_SCOPED_SHEET = `
${CASCADE_HEADER}

@layer utilities {
  @scope ([data-plugin='glados']) {
    .cc-scoped-only {
      color: rgb(6, 255, 140);
    }
  }
}
`

const STOCK_TAILWIND_PLUGIN_SHEET = `
${CASCADE_HEADER}

@layer base {
  button.cc-button {
    background-color: transparent;
  }
}

@layer utilities {
  .cc-plugin-accent {
    border-color: rgb(148, 138, 227);
  }
}
`

const LAYERED_CSS_MODULE_SHEET = `
${CASCADE_HEADER}

@layer components {
  .cc_module_card_hash {
    border-radius: 4px;
    background-color: var(--cc-sw-surface);
  }
}
`

const UNLAYERED_THIRD_PARTY_SHEET = `
.cc-xterm-widget {
  background-color: rgb(12, 11, 11);
  color: var(--cc-brand);
}
`

const injectedStyles: HTMLStyleElement[] = []

function injectStyles(sheets: string[]): void {
  for (const css of sheets) {
    const el = document.createElement('style')
    el.setAttribute('data-cascade-fixture', 'true')
    el.textContent = css
    document.head.appendChild(el)
    injectedStyles.push(el)
  }
}

function clearFixture(): void {
  for (const el of injectedStyles.splice(0)) {
    el.remove()
  }
  document.documentElement.removeAttribute('data-theme')
}

function FixtureSurface() {
  return (
    <div>
      <button type="button" className="cc-button" data-testid="btn-default">
        Default
      </button>

      <button
        type="button"
        className="cc-button cc-pad-tight cc-btn-bg-override cc-plugin-accent"
        data-testid="btn-override"
      >
        Override
      </button>

      <div className="cc-scoped-only" data-testid="host-outside-scope">
        Host outside scope
      </div>

      <div data-plugin="glados" data-testid="glados-root">
        <div className="cc-scoped-only" data-testid="glados-inside-scope">
          Inside GLaDOS
        </div>
      </div>

      <div data-plugin="glados" data-testid="glados-portal">
        <span className="cc-scoped-only" data-testid="glados-portal-item">
          Portaled menu item
        </span>
      </div>

      <div
        className="cc_module_card_hash cc-module-override"
        data-testid="layered-module"
      >
        Layered CSS Module
      </div>

      <div className="cc-xterm-widget" data-testid="xterm-widget">
        xterm
      </div>
    </div>
  )
}

describe('CascadeContract 5-layer fixture', () => {
  afterEach(async () => {
    await cleanup()
    clearFixture()
  })

  for (const order of ['host-first', 'plugin-first'] as const) {
    it(`preserves layer precedence, scoping, and live theme switching (${order})`, async () => {
      const sheets =
        order === 'host-first'
          ? [
              HOST_SHEET,
              GLADOS_SCOPED_SHEET,
              STOCK_TAILWIND_PLUGIN_SHEET,
              LAYERED_CSS_MODULE_SHEET,
              UNLAYERED_THIRD_PARTY_SHEET,
            ]
          : [
              GLADOS_SCOPED_SHEET,
              STOCK_TAILWIND_PLUGIN_SHEET,
              LAYERED_CSS_MODULE_SHEET,
              UNLAYERED_THIRD_PARTY_SHEET,
              HOST_SHEET,
            ]

      injectStyles(sheets)
      document.documentElement.setAttribute('data-theme', 'dark')

      await render(<FixtureSurface />)
      // Browser test files share one page, so the pointer may rest wherever
      // an earlier file left it, such as over btn-default at the top-left.
      // Park it on an element with no :hover rule so the assertions below
      // read the resting state.
      await userEvent.hover(page.getByTestId('xterm-widget'))

      // 1. Base preflight in @layer base never beats @layer components primitive.
      const btnDefault = document.querySelector<HTMLElement>(
        '[data-testid="btn-default"]',
      )!
      expect(getComputedStyle(btnDefault).backgroundColor).toBe(
        'rgb(26, 24, 24)',
      )
      expect(getComputedStyle(btnDefault).paddingTop).toBe('8px')

      // 2. @layer utilities beats @layer components (and stock plugin utilities work).
      const btnOverride = document.querySelector<HTMLElement>(
        '[data-testid="btn-override"]',
      )!
      expect(getComputedStyle(btnOverride).paddingTop).toBe('4px')
      expect(getComputedStyle(btnOverride).backgroundColor).toBe(
        'rgb(10, 20, 30)',
      )
      expect(getComputedStyle(btnOverride).borderTopColor).toBe(
        'rgb(148, 138, 227)',
      )

      // 3. Layered CSS Module in @layer components yields to @layer utilities.
      const layeredModule = document.querySelector<HTMLElement>(
        '[data-testid="layered-module"]',
      )!
      expect(getComputedStyle(layeredModule).borderRadius).toBe('12px')
      expect(getComputedStyle(layeredModule).backgroundColor).toBe(
        'rgb(26, 24, 24)',
      )

      // 4. @scope ([data-plugin="glados"]) applies inside root & portal, never outside.
      const hostOutside = document.querySelector<HTMLElement>(
        '[data-testid="host-outside-scope"]',
      )!
      const gladosInside = document.querySelector<HTMLElement>(
        '[data-testid="glados-inside-scope"]',
      )!
      const gladosPortalItem = document.querySelector<HTMLElement>(
        '[data-testid="glados-portal-item"]',
      )!
      expect(getComputedStyle(hostOutside).color).not.toBe('rgb(6, 255, 140)')
      expect(getComputedStyle(gladosInside).color).toBe('rgb(6, 255, 140)')
      expect(getComputedStyle(gladosPortalItem).color).toBe('rgb(6, 255, 140)')

      // 5. Unlayered third-party widget reads live --color-* tokens.
      const xtermWidget = document.querySelector<HTMLElement>(
        '[data-testid="xterm-widget"]',
      )!
      expect(getComputedStyle(xtermWidget).backgroundColor).toBe(
        'rgb(12, 11, 11)',
      )
      expect(getComputedStyle(xtermWidget).color).toBe('rgb(255, 158, 165)')

      // 6. Live [data-theme="high-contrast"] updates host primitives & xterm.
      document.documentElement.setAttribute('data-theme', 'high-contrast')
      expect(getComputedStyle(btnDefault).backgroundColor).toBe(
        'rgb(12, 12, 12)',
      )
      expect(getComputedStyle(xtermWidget).color).toBe('rgb(255, 220, 120)')
    })
  }

  it('preserves :hover on a primitive when caller overrides base background via state custom property', async () => {
    injectStyles([HOST_SHEET])
    document.documentElement.setAttribute('data-theme', 'dark')

    await render(<FixtureSurface />)

    const btnOverride = document.querySelector<HTMLElement>(
      '[data-testid="btn-override"]',
    )!
    expect(getComputedStyle(btnOverride).backgroundColor).toBe(
      'rgb(10, 20, 30)',
    )

    // Hovering via real Playwright pointer preserves :hover state!
    await userEvent.hover(page.getByTestId('btn-override'))
    expect(getComputedStyle(btnOverride).backgroundColor).toBe(
      'rgb(42, 40, 40)',
    )
  })
})
