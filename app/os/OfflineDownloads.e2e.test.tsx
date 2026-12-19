import type { CSSProperties } from 'react'
import { afterEach, describe, expect, it } from 'vitest'
import { cleanup, render } from 'vitest-browser-react'

import '@s4wave/web/style/app.css'

import type { SkiffOSWorkspace } from '@go/github.com/s4wave/spacewave/os/workspace/workspace.pb.js'

import {
  OfflineDownloadsHarness,
  type OfflineDownloadsHarnessProps,
} from './OfflineDownloadsHarness.js'
import type { Listing, SpaceSource } from './project-sources.js'

// The flow runs the real section and model over an in-memory Space in a
// real engine (Chromium here, WebKit through the same file): choose a
// folder, read the pin back, see it refused when the folder changes, pin
// the folder again and clear it, keeping every other pin of the draft.

const root = 'aa'.repeat(34)
const newer = 'bb'.repeat(34)
const base: SkiffOSWorkspace = {
  name: 'Lab VM',
  board: 'intel/x64',
  layers: [{ name: 'intel/x64' }],
  skiffosSourceKey: 'git/skiffos',
  skiffosRevision: '0123456789abcdef0123456789abcdef01234567',
  buildrootRevision: 'fedcba9876543210fedcba9876543210fedcba98',
}
const sources: Listing<SpaceSource> = {
  state: 'loaded',
  items: [
    { key: 'fs/dl', kind: 'unixfs' },
    { key: 'fs/host', kind: 'hostVolume' },
    { key: 'git/skiffos', kind: 'repo' },
  ],
}

async function renderPane(width: number, p: OfflineDownloadsHarnessProps) {
  const screen = await render(
    <div
      data-testid="pane"
      className="viewer-pane bg-background-primary w-(--pane-width) p-3"
      style={{ '--pane-width': `${width}px` } as CSSProperties}
    >
      <OfflineDownloadsHarness {...p} />
    </div>,
  )
  const pane = screen.getByTestId('pane').element() as HTMLElement
  return { screen, pane }
}

// draft reads the harness's draft back.
function draft(pane: HTMLElement): SkiffOSWorkspace {
  const text = pane.querySelector('[data-testid="draft"]')?.textContent ?? '{}'
  return JSON.parse(text) as SkiffOSWorkspace
}

// fits checks that nothing scrolls sideways and every control is 24px.
function fits(pane: HTMLElement) {
  expect(pane.scrollWidth).toBeLessThanOrEqual(pane.clientWidth)
  const small = [...pane.querySelectorAll<HTMLElement>('button, select')]
    .filter((el) => {
      const r = el.getBoundingClientRect()
      return r.width > 0 && (r.height < 24 || r.width < 24)
    })
    .map((el) => el.textContent ?? el.outerHTML)
  expect(small, small.join('\n')).toEqual([])
}

// otherPins is every draft field but the downloads pair.
function otherPins(ws: SkiffOSWorkspace) {
  const { downloadsSourceKey: _k, downloadsRevision: _r, ...rest } = ws
  return rest
}

describe('OfflineDownloads', () => {
  afterEach(() => {
    void cleanup()
  })

  it('chooses, reads back, re-pins and clears a folder', async () => {
    const props = {
      initial: base,
      sources,
      roots: { 'fs/dl': root },
      editable: true,
    }
    const { screen, pane } = await renderPane(1280, props)
    await screen.getByRole('button', { name: 'Choose folder' }).click()
    // Only folders are offered: not the Git source, nor the host volume.
    const options = [...pane.querySelectorAll('select option')].map(
      (o) => (o as HTMLOptionElement).value,
    )
    expect(options).toEqual(['', 'fs/dl'])
    await screen
      .getByRole('combobox', { name: 'Downloads folder' })
      .selectOptions('fs/dl')
    await screen.getByRole('button', { name: 'Pin this folder' }).click()

    let ws = draft(pane)
    expect(ws.downloadsSourceKey).toBe('fs/dl')
    expect(ws.downloadsRevision).toBe(root)
    expect(otherPins(ws)).toEqual(base)
    expect(pane.textContent).toContain('Builds read Buildroot archives')
    expect(pane.textContent).toContain(root)
    expect(pane.querySelector('[role="alert"]')).toBeNull()

    // The folder changes in the Space: the old pin is refused, and one
    // press pins its current contents.
    await screen.rerender(
      <div
        data-testid="pane"
        className="viewer-pane bg-background-primary w-(--pane-width) p-3"
        style={{ '--pane-width': '1280px' } as CSSProperties}
      >
        <OfflineDownloadsHarness {...props} roots={{ 'fs/dl': newer }} />
      </div>,
    )
    const alert = pane.querySelector('[role="alert"]')
    expect(alert?.textContent).toContain('changed since it was pinned')
    await screen.getByRole('button', { name: 'Pin current contents' }).click()
    ws = draft(pane)
    expect(ws.downloadsRevision).toBe(newer)
    expect(otherPins(ws)).toEqual(base)
    expect(pane.querySelector('[role="alert"]')).toBeNull()

    await screen.getByRole('button', { name: 'Clear' }).click()
    ws = draft(pane)
    expect(ws.downloadsSourceKey).toBeUndefined()
    expect(ws.downloadsRevision).toBeUndefined()
    expect(ws).toEqual(base)
    expect(pane.textContent).toContain('No offline downloads')
  })

  it('refuses a saved pin the Worker would refuse, with the fix', async () => {
    const cases: [SkiffOSWorkspace, RegExp][] = [
      [
        { ...base, downloadsSourceKey: '/home/me/dl', downloadsRevision: root },
        /Paths on a computer/,
      ],
      [
        { ...base, downloadsSourceKey: 'fs/gone', downloadsRevision: root },
        /not in this Space/,
      ],
      [
        { ...base, downloadsSourceKey: 'git/skiffos', downloadsRevision: root },
        /not a folder/,
      ],
      [
        { ...base, downloadsSourceKey: 'fs/host', downloadsRevision: root },
        /computer's disk/,
      ],
      [{ ...base, downloadsSourceKey: 'fs/dl' }, /without a version/],
      [{ ...base, downloadsRevision: root }, /without a folder/],
    ]
    for (const [initial, text] of cases) {
      const { pane } = await renderPane(520, {
        initial,
        sources,
        roots: { 'fs/dl': root },
        editable: true,
      })
      expect(pane.querySelector('[role="alert"]')?.textContent).toMatch(text)
      fits(pane)
      await cleanup()
    }
  })

  it('shows a reader the pin and its check without presses', async () => {
    const { pane } = await renderPane(520, {
      initial: {
        ...base,
        downloadsSourceKey: 'fs/dl',
        downloadsRevision: root,
      },
      sources,
      roots: { 'fs/dl': root },
      editable: false,
    })
    expect(pane.textContent).toContain('fs/dl')
    expect(pane.textContent).toContain('Builds read Buildroot archives')
    // FactRow's copy presses stay; no press changes the draft.
    const presses = [...pane.querySelectorAll('button')].map(
      (b) => b.textContent?.trim() ?? '',
    )
    for (const t of presses) expect(t).not.toMatch(/Choose|Change|Clear|Pin/)
  })

  for (const width of [1280, 520])
    it(`fits a ${width}px pane while choosing`, async () => {
      const { screen, pane } = await renderPane(width, {
        initial: {
          ...base,
          downloadsSourceKey: 'fs/dl',
          downloadsRevision: newer,
        },
        sources,
        roots: { 'fs/dl': root },
        editable: true,
      })
      fits(pane)
      await screen.getByRole('button', { name: 'Change folder' }).click()
      await screen
        .getByRole('combobox', { name: 'Downloads folder' })
        .selectOptions('fs/dl')
      fits(pane)
    })
})
