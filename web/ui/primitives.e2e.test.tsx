/**
 * Browser E2E tests for Phase 2 PrimitiveKit controls (Button and Input).
 *
 * Verifies in Chromium and WebKit that:
 * 1. Button and Input variants render from @layer components using --sw-* tokens.
 * 2. Caller Tailwind utilities in @layer utilities override base layout/size
 *    properties natively without cnfast.
 * 3. Button state custom properties preserve :hover when a caller overrides
 *    --btn-bg.
 * 4. buttonVariants() produces the same computed styles as <Button /> for
 *    downstream callers (such as GLaDOS wizards).
 */
import { describe, it, expect, afterEach } from 'vitest'
import { page, userEvent } from 'vitest/browser'
import { render, cleanup } from 'vitest-browser-react'

import { Button } from './button.js'
import { buttonVariants } from './button-variants.js'
import { Input } from './input.js'

// contrastRatio reads the WCAG contrast of an element's text against its own
// background composited over an opaque surface color.
function contrastRatio(el: HTMLElement, surface: string): number {
  const canvas = document.createElement('canvas')
  canvas.width = canvas.height = 1
  const ctx = canvas.getContext('2d', { willReadFrequently: true })!
  const paint = (color: string): number => {
    ctx.fillStyle = color
    ctx.fillRect(0, 0, 1, 1)
    const [r, g, b] = Array.from(ctx.getImageData(0, 0, 1, 1).data, (v) => {
      const c = v / 255
      return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4
    })
    return 0.2126 * r + 0.7152 * g + 0.0722 * b
  }
  const style = getComputedStyle(el)
  paint(surface)
  const back = paint(style.backgroundColor)
  const text = paint(style.color)
  return (Math.max(back, text) + 0.05) / (Math.min(back, text) + 0.05)
}

describe('PrimitiveKit Button and Input', () => {
  afterEach(async () => {
    document.documentElement.removeAttribute('data-theme')
    await cleanup()
  })

  it('renders Button variants and lets caller Tailwind utilities override without cnfast', async () => {
    await render(
      <div>
        <Button data-testid="btn-default">Save</Button>
        <Button
          variant="outline"
          size="sm"
          className="h-12 px-6"
          data-testid="btn-override"
        >
          Override
        </Button>
        <a
          href="#wizard"
          className={buttonVariants({ variant: 'brandSoft', size: 'sm' })}
          data-testid="btn-variants-link"
        >
          Wizard link
        </a>
      </div>,
    )

    const btnDefault = document.querySelector<HTMLElement>(
      '[data-testid="btn-default"]',
    )!
    expect(btnDefault.dataset['variant']).toBe('default')
    expect(btnDefault.dataset['size']).toBe('default')
    expect(getComputedStyle(btnDefault).height).toBe('36px')
    expect(getComputedStyle(btnDefault).display).toBe('inline-flex')

    // Tailwind h-12 (48px) and px-6 (24px) in @layer utilities beat size="sm" (32px / 12px) in @layer components.
    const btnOverride = document.querySelector<HTMLElement>(
      '[data-testid="btn-override"]',
    )!
    expect(getComputedStyle(btnOverride).height).toBe('48px')
    expect(getComputedStyle(btnOverride).paddingLeft).toBe('24px')
    expect(getComputedStyle(btnOverride).borderTopWidth).toBe('1px')

    // buttonVariants() matches <Button variant="brandSoft" size="sm" />.
    const link = document.querySelector<HTMLElement>(
      '[data-testid="btn-variants-link"]',
    )!
    expect(getComputedStyle(link).height).toBe('32px')
    expect(getComputedStyle(link).borderTopWidth).toBe('1px')
  })

  it('preserves Button :hover when caller sets --btn-bg', async () => {
    await render(
      <Button
        variant="outline"
        className="[--btn-bg:rgb(10,20,30)]"
        data-testid="btn-hover"
      >
        Hover me
      </Button>,
    )

    const btn = document.querySelector<HTMLElement>(
      '[data-testid="btn-hover"]',
    )!
    expect(getComputedStyle(btn).backgroundColor).toBe('rgb(10, 20, 30)')

    await userEvent.hover(page.getByTestId('btn-hover'))
    expect(getComputedStyle(btn).backgroundColor).not.toBe('rgb(10, 20, 30)')
  })

  it.each(['dark', 'high-contrast'])(
    'keeps destructive button labels readable in the %s theme',
    async (theme) => {
      const variants = [
        'dangerGhost',
        'destructiveOutline',
        'destructiveSubtle',
        'errorGhost',
      ] as const
      const surfaces = [
        'bg-background',
        'bg-background-card',
        'bg-background-secondary',
      ]
      // The --sw-* aliases resolve on the root, so the theme is set there.
      document.documentElement.setAttribute('data-theme', theme)
      await render(
        <div>
          {surfaces.map((surface) => (
            <div
              key={surface}
              data-surface={surface}
              className={`text-foreground ${surface}`}
            >
              {variants.map((variant) => (
                <Button
                  key={variant}
                  variant={variant}
                  data-testid={`${surface}-${variant}`}
                  className="transition-none"
                >
                  Remove
                </Button>
              ))}
            </div>
          ))}
        </div>,
      )

      // Rest colors need the pointer off the buttons, and an earlier test may
      // have left it where the first one now is.
      await userEvent.hover(
        page.getByTestId('bg-background-secondary-errorGhost'),
      )

      const low: string[] = []
      for (const surface of surfaces) {
        const pane = document.querySelector<HTMLElement>(
          `[data-surface="${surface}"]`,
        )!
        const back = getComputedStyle(pane).backgroundColor
        for (const variant of variants) {
          const id = `${surface}-${variant}`
          const btn = document.querySelector<HTMLElement>(
            `[data-testid="${id}"]`,
          )!
          const check = (state: string) => {
            const ratio = contrastRatio(btn, back)
            if (ratio < 4.5) low.push(`${id} ${state} ${ratio.toFixed(2)}`)
          }
          check('rest')
          const { color, backgroundColor } = getComputedStyle(btn)
          await userEvent.hover(page.getByTestId(id))
          check('hover')
          // errorGhost has no hover treatment of its own.
          if (variant === 'errorGhost') continue
          const hover = getComputedStyle(btn)
          expect([hover.color, hover.backgroundColor], id).not.toEqual([
            color,
            backgroundColor,
          ])
        }
      }
      expect(low).toEqual([])
    },
  )

  it('renders Input variants, aria-invalid, and caller Tailwind overrides', async () => {
    await render(
      <div>
        <Input variant="toolbar" data-testid="input-toolbar" />
        <Input
          variant="search"
          className="h-12"
          aria-invalid="true"
          data-testid="input-search"
        />
      </div>,
    )

    const toolbar = document.querySelector<HTMLElement>(
      '[data-testid="input-toolbar"]',
    )!
    expect(toolbar.dataset['variant']).toBe('toolbar')
    expect(getComputedStyle(toolbar).height).toBe('28px')

    const search = document.querySelector<HTMLElement>(
      '[data-testid="input-search"]',
    )!
    expect(getComputedStyle(search).height).toBe('48px')
    expect(getComputedStyle(search).paddingLeft).toBe('36px')
  })
})
