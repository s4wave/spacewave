/**
 * Browser E2E test verifying @s4wave/ui inside a stock shadcn/Tailwind host app
 * whose :root defines conflicting --color-primary and --color-background values.
 *
 * Proves that --sw-* public tokens prevent silent color collisions in third-party
 * hosts, while explicitly binding --sw-color-primary (as Spacewave's tokens.css
 * does) overrides the fallback live.
 */
import { describe, it, expect, afterEach } from 'vitest'
import { render, cleanup } from 'vitest-browser-react'

import { Badge, Button, Input } from './src/index.js'

const SHADCN_HOST_OVERRIDE = `
.standalone-shadcn-host {
  --color-primary: rgb(0, 128, 255);
  --color-background: rgb(255, 255, 255);
  --sw-color-primary: initial;
  --sw-color-bg: initial;
}

.spacewave-themed-host {
  --sw-color-primary: rgb(148, 138, 227);
}
`

let styleEl: HTMLStyleElement | null = null

describe('@s4wave/ui standalone host collision check', () => {
  afterEach(async () => {
    await cleanup()
    styleEl?.remove()
    styleEl = null
  })

  it('ignores conflicting shadcn --color-primary and inherits --sw-color-primary when bound', async () => {
    styleEl = document.createElement('style')
    styleEl.textContent = SHADCN_HOST_OVERRIDE
    document.head.appendChild(styleEl)

    await render(
      <div>
        <div className="standalone-shadcn-host">
          <Button data-testid="standalone-btn">Standalone</Button>
          <Badge data-testid="standalone-badge">v1</Badge>
          <Input variant="config" data-testid="standalone-input" />
        </div>
        <div className="spacewave-themed-host">
          <Button data-testid="themed-btn">Themed</Button>
        </div>
      </div>,
    )

    const standaloneBtn = document.querySelector<HTMLElement>(
      '[data-testid="standalone-btn"]',
    )!
    const standaloneBadge = document.querySelector<HTMLElement>(
      '[data-testid="standalone-badge"]',
    )!
    const themedBtn = document.querySelector<HTMLElement>(
      '[data-testid="themed-btn"]',
    )!

    // Must NOT pick up the shadcn host's rgb(0, 128, 255); uses --sw-color-primary fallback (#cf2849 = rgb(207, 40, 73)).
    expect(getComputedStyle(standaloneBtn).backgroundColor).toBe(
      'rgb(207, 40, 73)',
    )
    expect(getComputedStyle(standaloneBadge).backgroundColor).toBe(
      'rgb(207, 40, 73)',
    )

    // When --sw-color-primary is bound, Button inherits it live.
    expect(getComputedStyle(themedBtn).backgroundColor).toBe(
      'rgb(148, 138, 227)',
    )
  })
})
