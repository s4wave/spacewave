import { beforeEach, describe, expect, it } from 'vitest'
import { page } from 'vitest/browser'
import { cleanup, render } from 'vitest-browser-react'

import '@s4wave/web/style/app.css'

import { Routes, RouterProvider } from '@s4wave/web/router/router.js'
import { DocsRoutes } from '@s4wave/app/routes/DocsRoutes.js'

describe('PreBlock', () => {
  beforeEach(async () => {
    await cleanup()
  })

  it('frames a fenced block in a CodeBlock over its highlighting', async () => {
    // The article opens with a sh fence that the build highlighted.
    await render(
      <RouterProvider
        path="/docs/developers/sync/build-a-live-application"
        onNavigate={() => {}}
      >
        <Routes fullPath>{DocsRoutes}</Routes>
      </RouterProvider>,
    )
    const block = page.getByRole('region', { name: 'sh' }).first()
    await expect.element(block).toBeInTheDocument()
    await expect
      .element(block.getByRole('button', { name: 'Copy sh' }))
      .toBeInTheDocument()

    // The header sits right on the cv-code frame in the spectrum palette, and
    // the wrapper keeps the block's margin in the article.
    const section = block.element()
    const codeFrame = section.querySelector('.cv-code')
    expect(codeFrame).not.toBeNull()
    expect(getComputedStyle(codeFrame!).marginTop).toBe('0px')
    expect(getComputedStyle(codeFrame!).backgroundColor).toBe('rgb(34, 34, 34)')
    const wrap = section.closest('[data-docs-code]')
    expect(wrap).not.toBeNull()
    expect(getComputedStyle(wrap!).marginTop).toBe('24px')
  })
})
