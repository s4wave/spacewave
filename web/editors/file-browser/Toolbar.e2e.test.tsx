import { describe, expect, it } from 'vitest'
import { page, server } from 'vitest/browser'
import { render } from 'vitest-browser-react'

import { Toolbar } from './Toolbar.js'

const buttonNames = [
  'Back',
  'Forward',
  'Up',
  'New folder',
  'Upload files',
  'Open search',
]

describe('file browser toolbar', () => {
  it('draws every icon button at one size on one center line', async () => {
    await render(
      <div className="bg-background-primary w-200 p-2" data-testid="toolbar">
        <Toolbar
          currentPath="/docs"
          canGoBack
          canGoUp
          onBack={() => {}}
          onForward={() => {}}
          onUp={() => {}}
          onNewFolder={() => {}}
          onUploadFiles={() => {}}
        />
      </div>,
    )
    await expect
      .element(page.getByRole('button', { name: 'Open search' }))
      .toBeVisible()

    const boxes = buttonNames.map((name) => {
      const el = page.getByRole('button', { name }).element()
      const rect = el.getBoundingClientRect()
      return {
        name,
        width: rect.width,
        height: rect.height,
        centerY: rect.top + rect.height / 2,
        background: getComputedStyle(el).backgroundColor,
      }
    })

    await page.screenshot({
      path: `__screenshots__/file-browser-toolbar/${server.browser}.png`,
      element: page.getByTestId('toolbar'),
    })

    const [first] = boxes
    for (const box of boxes) {
      expect(box, box.name).toMatchObject({
        width: first.width,
        height: first.height,
        centerY: first.centerY,
        background: first.background,
      })
    }
  })
})
