import { expect, it, vi } from 'vitest'
import { page, userEvent } from 'vitest/browser'
import { render } from 'vitest-browser-react'

import { ForgeViewerShell } from './ForgeViewerShell.js'

it('keeps Forge navigation and actions reachable through touch rotation', async () => {
  // Exercise each control region, including compact controls supplied by a viewer.
  const coarse = matchMedia('(pointer: coarse)').matches
  const openTask = vi.fn()
  await render(
    <div className="viewer-pane h-dvh w-full">
      <ForgeViewerShell
        icon={<span>F</span>}
        title="Job"
        stateKey="touch-job"
        headerActions={[{ id: 'job', label: 'Create Job', onClick: vi.fn() }]}
        actions={[{ label: 'Start Worker', onClick: vi.fn() }]}
        tabs={[
          {
            id: 'tasks',
            label: 'Tasks',
            content: (
              <button
                type="button"
                className="h-7 px-2 text-xs"
                onClick={openTask}
              >
                Open task
              </button>
            ),
          },
          { id: 'overview', label: 'Overview', content: 'Overview' },
        ]}
      />
    </div>,
  )

  // The shell supplies the touch floor while the mouse layout keeps its compact controls.
  for (const [width, height] of [
    [390, 844],
    [360, 780],
    [844, 390],
  ]) {
    await page.viewport(width, height)
    // Check every press the bar draws at this width, whether the views
    // show as presses or fold into the one View press, and the viewer's own
    // compact control.
    const header = page.getByRole('banner').element()
    const presses = [
      ...header.querySelectorAll<HTMLButtonElement>('button'),
      page.getByRole('button', { name: 'Open task', exact: true }).element(),
    ].filter((b) => b.getBoundingClientRect().width > 0)
    const names = presses.map(
      (b) => b.getAttribute('aria-label') ?? b.textContent ?? '',
    )
    expect(names).toContain('Create Job')
    expect(names).toContain('Start Worker')
    expect(names.some((n) => n === 'Overview' || n.startsWith('View:'))).toBe(
      true,
    )
    for (const press of presses) {
      const rect = press.getBoundingClientRect()
      if (coarse) {
        expect(rect.width).toBeGreaterThanOrEqual(44)
        expect(rect.height).toBeGreaterThanOrEqual(44)
      } else {
        expect(rect.height).toBeLessThan(44)
      }
      expect(rect.x).toBeGreaterThanOrEqual(0)
      expect(rect.y).toBeGreaterThanOrEqual(0)
      expect(rect.right).toBeLessThanOrEqual(width)
      expect(rect.bottom).toBeLessThanOrEqual(height)
    }
    expect(document.documentElement.scrollWidth).toBeLessThanOrEqual(width)
  }

  // The enlarged content target retains its action.
  await userEvent.click(
    page.getByRole('button', { name: 'Open task', exact: true }),
  )
  expect(openTask).toHaveBeenCalledOnce()
})
