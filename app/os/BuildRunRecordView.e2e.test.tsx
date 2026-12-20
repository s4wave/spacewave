import type { CSSProperties } from 'react'
import { afterEach, describe, expect, it } from 'vitest'
import { cleanup, render } from 'vitest-browser-react'

import '@s4wave/web/style/app.css'

import {
  recordFixtures,
  recordViewProps,
  type RecordFixture,
} from './build-run-record-fixtures.js'
import { BuildRunRecordView } from './BuildRunRecordViewer.js'

// The layout checks run in a real engine (Chromium here, WebKit through the
// same file) at a wide and a narrow pane, as the OS Editor's checks do.

const widths = [1280, 520]

async function renderPane(width: number, f: RecordFixture) {
  const screen = await render(
    <div
      data-testid="pane"
      className="viewer-pane bg-background-primary h-(--pane-height) w-(--pane-width)"
      style={
        {
          '--pane-width': `${width}px`,
          '--pane-height': '800px',
        } as CSSProperties
      }
    >
      <BuildRunRecordView {...recordViewProps(f)} />
    </div>,
  )
  return screen.getByTestId('pane').element() as HTMLElement
}

// fits checks that nothing scrolls sideways and that every control has a
// name and a 24px target.
function fits(pane: HTMLElement) {
  expect(pane.scrollWidth).toBeLessThanOrEqual(pane.clientWidth)
  expect(document.documentElement.scrollWidth).toBeLessThanOrEqual(
    window.innerWidth,
  )
  const unnamed = controls(pane)
    .filter((el) => !accessibleName(el))
    .map((el) => el.outerHTML.slice(0, 120))
  expect(unnamed, unnamed.join('\n')).toEqual([])
  const small = controls(pane)
    .filter((el) => {
      const r = el.getBoundingClientRect()
      return r.height < 24 || r.width < 24
    })
    .map((el) => accessibleName(el))
  expect(small, small.join('\n')).toEqual([])
}

// controls lists the visible interactive elements in the pane.
function controls(pane: HTMLElement): HTMLElement[] {
  return [
    ...pane.querySelectorAll<HTMLElement>('button, input, select'),
  ].filter((el) => {
    const r = el.getBoundingClientRect()
    return r.width > 0 && r.height > 0
  })
}

// accessibleName approximates the name a screen reader reads for a control.
function accessibleName(el: HTMLElement): string {
  return (
    el.getAttribute('aria-label') ||
    el.textContent?.trim() ||
    el.getAttribute('title') ||
    ''
  )
}

// labeled lists the text of the pane's labeled buttons.
function labeled(pane: HTMLElement): string[] {
  return [...pane.querySelectorAll('button')]
    .map((b) => b.textContent?.trim() ?? '')
    .filter((t) => t)
}

describe('BuildRunRecordView layout', () => {
  afterEach(() => {
    void cleanup()
  })

  for (const width of widths)
    for (const f of recordFixtures)
      it(`fits a ${width}px pane on a ${f} run record`, async () => {
        const pane = await renderPane(width, f)
        pane.querySelector('details')?.setAttribute('open', '')
        // Plan, start and copy belong to the OS Config's editor.
        for (const t of labeled(pane))
          expect(t).not.toMatch(/^(Plan|Start|Copy images)/)
        const cancel = labeled(pane).includes('Cancel build')
        expect(cancel).toBe(f === 'running-writer')
        if (f === 'refused' || f === 'missing')
          expect(pane.querySelector('[role="alert"]')).not.toBeNull()
        // The run's host shows under the bar and is never offered to change.
        const host = [...pane.querySelectorAll('[role="status"]')].map(
          (s) => s.textContent ?? '',
        )
        if (f === 'running-writer')
          expect(host).toContain('Connected. This run is on Lab workstation.')
        if (f === 'host-unavailable')
          expect(host).toContain(
            'Host unavailable. Lab workstation is offline. The run stays on it; its progress returns when it does.',
          )
        expect(pane.querySelector('select')).toBeNull()
        fits(pane)
      })
})
