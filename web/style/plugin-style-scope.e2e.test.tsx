/* oxlint-disable shadcn/no-unknown-classes -- tests synthetic scoped plugin stylesheet */
/**
 * Browser E2E tests for Phase 3 PluginStyleScope (promoted from GLaDOS ViewerRoot).
 *
 * Verifies in Chromium and WebKit that:
 * 1. createPluginStyleScope isolates scoped rules to ViewerRoot and portaled
 *    elements carrying viewerScope.
 * 2. ViewerRoot establishes the shared named `pane` size container so
 *    `@container pane (...)` rules respond to the pane box.
 * 3. Distinct plugin CSS builds receive distinct content-hashed sheetHref keys.
 */
import { describe, it, expect, afterEach } from 'vitest'
import { render, cleanup } from 'vitest-browser-react'

import { createPluginStyleScope, hashStyleText } from './PluginStyleScope.js'

const DEMO_PLUGIN_CSS = `
@layer properties, theme, base, components, utilities;
@layer utilities {
  @scope ([data-demo-plugin]) {
    .demo-accent {
      color: rgb(6, 255, 140);
    }
    @container pane (width >= 20rem) {
      .demo-pane-wide {
        padding-left: 24px;
      }
    }
  }
}
`

describe('PluginStyleScope', () => {
  afterEach(async () => {
    await cleanup()
  })

  it('scopes styles to ViewerRoot + portals and provides named pane container', async () => {
    const scope = createPluginStyleScope({
      scopeAttr: 'data-demo-plugin',
      css: DEMO_PLUGIN_CSS,
    })
    const { ViewerRoot, viewerScope } = scope

    await render(
      <div>
        <div className="demo-accent" data-testid="outside">
          Outside
        </div>
        <div className="h-64 w-96">
          <ViewerRoot>
            <div className="demo-accent demo-pane-wide" data-testid="inside">
              Inside
            </div>
          </ViewerRoot>
        </div>
        <div {...viewerScope} data-testid="portal-host">
          <span className="demo-accent" data-testid="portal-item">
            Portaled
          </span>
        </div>
      </div>,
    )

    const outside = document.querySelector<HTMLElement>(
      '[data-testid="outside"]',
    )!
    const inside = document.querySelector<HTMLElement>(
      '[data-testid="inside"]',
    )!
    const portalItem = document.querySelector<HTMLElement>(
      '[data-testid="portal-item"]',
    )!

    expect(getComputedStyle(outside).color).not.toBe('rgb(6, 255, 140)')
    expect(getComputedStyle(inside).color).toBe('rgb(6, 255, 140)')
    expect(getComputedStyle(inside).paddingLeft).toBe('24px')
    expect(getComputedStyle(portalItem).color).toBe('rgb(6, 255, 140)')
  })

  it('produces distinct content-hashed sheetHref values for different builds', () => {
    const h1 = hashStyleText('data-demo-plugin', '.a{color:red}')
    const h2 = hashStyleText('data-demo-plugin', '.a{color:blue}')
    expect(h1).not.toBe(h2)
    expect(h1.startsWith('data-demo-plugin-')).toBe(true)
  })
})
