import { afterEach, describe, expect, it } from 'vitest'
import { expectNoOverflow } from '@s4wave/web/test/overflow.js'
import { page } from 'vitest/browser'
import { cleanup, render } from 'vitest-browser-react'

import '@s4wave/web/style/app.css'

import { RouterProvider } from '@s4wave/web/router/router.js'

import { DownloadPage } from './DownloadPage.js'

// renderDownloadPage renders the download page in a phone-width frame.
async function renderDownloadPage(cliOnly = false) {
  await page.viewport(360, 800)
  return render(
    <RouterProvider path="/download" onNavigate={() => {}}>
      <div className="bg-background-landing flex h-200 w-90 flex-col">
        <DownloadPage cliOnly={cliOnly} />
      </div>
    </RouterProvider>,
  )
}

describe('Download page at 360px', () => {
  afterEach(cleanup)

  it('wraps the main download, tiles and Windows steps without overflow', async () => {
    // Render the app download page in a phone-width frame.
    const screen = await renderDownloadPage()
    const root = screen.container.firstElementChild as HTMLElement

    // The main download and every tile are visible.
    await expect
      .element(page.getByRole('heading', { level: 2, name: 'Windows' }))
      .toBeInTheDocument()
    await expect
      .element(page.getByRole('link', { name: 'Intel', exact: false }).first())
      .toBeInTheDocument()

    // The main download leads the page in full.
    await page.screenshot({
      path: '__screenshots__/download/narrow-360-top.png',
    })

    // Open the Windows steps, whose press wraps under the notice text.
    const press = page.getByRole('button', { name: 'Show steps' })
    await press.click()
    await expect
      .element(page.getByRole('button', { name: 'Hide steps' }))
      .toBeVisible()
    await expect.element(page.getByText('Run anyway')).toBeVisible()

    // Wait for the steps to finish opening, so the last one shows in full.
    const last = page.getByText(/only do this once/).element()
    await expect
      .poll(() => {
        const clip = last.closest('.overflow-hidden')?.getBoundingClientRect()
        const step = last.getBoundingClientRect()
        return !!clip && step.bottom <= clip.bottom + 1
      })
      .toBe(true)

    // Nothing passes the frame edge or scrolls sideways.
    expectNoOverflow(root)
    const notice = page.getByTestId('windows-smartscreen-notice').element()
    notice.scrollIntoView()
    await page.screenshot({
      path: '__screenshots__/download/narrow-360-windows.png',
    })
  })

  it('wraps the CLI install command and its copy press without overflow', async () => {
    // Render the command-line page in a phone-width frame.
    const screen = await renderDownloadPage(true)
    const root = screen.container.firstElementChild as HTMLElement

    // The install command shows in full beside its copy press.
    const copy = page.getByRole('button', { name: 'Copy command' }).first()
    await expect.element(copy).toBeInTheDocument()
    const command = page.getByText(/curl -fsSL .*linux-amd64/).element()
    expect(getComputedStyle(command).textOverflow).not.toBe('ellipsis')
    expect(command.scrollWidth).toBeLessThanOrEqual(command.clientWidth + 1)

    // Nothing passes the frame edge or scrolls sideways.
    expectNoOverflow(root)
    command.scrollIntoView({ block: 'center' })
    await expect.element(copy).toBeVisible()
    await page.screenshot({
      path: '__screenshots__/download/narrow-360-cli.png',
    })
  })
})
