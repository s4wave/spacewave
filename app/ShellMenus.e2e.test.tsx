/**
 * E2E tests for shell menus whose behavior depends on layout and hit testing,
 * with the real web/style/app.css:
 *
 * 1. The pointer over a disabled tab menu item reaches the reason it shows.
 * 2. F10 focuses the menu that shows, the full one or the compact one.
 */
import { afterEach, describe, expect, it, vi } from 'vitest'
import { userEvent } from 'vitest/browser'
import { cleanup, render } from 'vitest-browser-react'

import '@s4wave/web/style/app.css'

vi.mock('@s4wave/web/command/index.js', () => ({
  useCommands: () => [
    {
      command: { commandId: 'new', label: 'New', menuPath: 'File/New' },
      active: true,
      enabled: true,
    },
  ],
  useInvokeCommand: () => vi.fn(),
  useOpenCommand: () => vi.fn(),
}))

import { ShellMenuBar } from './ShellMenuBar.js'
import { ShellTabContextMenu } from './ShellTabContextMenu.js'

afterEach(() => void cleanup())

describe('ShellTabContextMenu', () => {
  it('shows why Split Right is disabled under the pointer', async () => {
    const noop = () => {}
    const screen = await render(
      <ShellTabContextMenu
        state={{ tabId: 'tab', x: 20, y: 20 }}
        canCloseTabs={false}
        canSplitTab={false}
        onClose={noop}
        onNewTab={noop}
        onRenameTab={noop}
        onDuplicateTab={noop}
        onSplitTab={noop}
        onPopoutTab={noop}
        onCloseOtherTabs={noop}
        onCloseTab={noop}
      />,
    )
    const item = screen.getByRole('menuitem', { name: 'Split Right' })
    await expect.element(item).toBeVisible()

    // The browser shows the title of the element it finds at the pointer.
    await expect
      .poll(() => {
        const { x, y, width, height } = item.element().getBoundingClientRect()
        return document
          .elementFromPoint(x + width / 2, y + height / 2)
          ?.closest('[title]')
          ?.getAttribute('title')
      })
      .toBe('Open a second tab to split right')
  })
})

describe('ShellMenuBar F10', () => {
  it.each([
    ['false', 'File'],
    ['true', 'Open app menu'],
  ])('with collapsed=%s focuses %s', async (collapsed, name) => {
    await render(
      <div className="shell-flexlayout">
        <div className="shell-menu-bar-overlay" data-menu-collapsed={collapsed}>
          <ShellMenuBar />
        </div>
      </div>,
    )
    await expect
      .poll(async () => {
        await userEvent.keyboard('{F10}')
        const active = document.activeElement
        return active?.getAttribute('aria-label') ?? active?.textContent
      })
      .toBe(name)
  })
})
