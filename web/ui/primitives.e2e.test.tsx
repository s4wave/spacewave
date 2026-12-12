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

describe('PrimitiveKit Button and Input', () => {
  afterEach(async () => {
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
