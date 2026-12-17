import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { resourceOf } from '@aptre/bldr-sdk/hooks/index.js'
import { PanelKind, ResultType } from '@s4wave/sdk/prom/prom.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

import { PromDashboardViewer } from './PromDashboardViewer.js'
import { formatClock } from './prom-view.js'

// reads holds the Dashboard and targets streams the viewer follows, in the
// order it opens them.
const { reads } = vi.hoisted(() => ({
  reads: {
    calls: 0,
    dash: null as unknown as Resource<unknown>,
    targets: null as unknown as Resource<unknown>,
    handle: null as unknown as Resource<unknown>,
    path: '/',
  },
}))

vi.mock('@aptre/bldr-sdk/hooks/useStreamingResource.js', () => ({
  useStreamingResource: () =>
    reads.calls++ % 2 === 0 ? reads.dash : reads.targets,
}))

// runtime chooses whether the viewer runs on a desktop Device.
const runtime = vi.hoisted(() => ({ isDesktop: false }))
vi.mock('@aptre/bldr', async (importActual) =>
  Object.defineProperty({ ...(await importActual<object>()) }, 'isDesktop', {
    get: () => runtime.isDesktop,
    enumerable: true,
  }),
)

vi.mock('@s4wave/web/hooks/useWatchTypedHandle.js', async (importActual) => ({
  ...(await importActual<object>()),
  useWatchTypedHandle: () => reads.handle,
}))

// container is the Space context the viewer reads its write access from.
const { container } = vi.hoisted(() => ({
  container: { canDeleteObjects: false } as Record<string, unknown>,
}))

vi.mock('@s4wave/web/contexts/space-container-context.js', () => ({
  SpaceContainerContext: { useContextSafe: () => container },
}))

vi.mock('@s4wave/app/alarm/AlarmStrip.js', () => ({
  AlarmStrip: () => null,
}))

vi.mock('@s4wave/web/router/router-context.js', () => ({
  usePath: () => reads.path,
  useNavigate: () => vi.fn(),
}))

// resource builds one stream's state.
function resource(
  value: unknown,
  error: Error | null = null,
  loading = false,
  last: unknown = null,
): Resource<unknown> {
  return resourceOf({ value, last, loading, error, retry: vi.fn() })
}

const worldState = resource({} as IWorldState) as Resource<IWorldState>

// promHandle builds a Dashboard handle whose queries never answer.
function promHandle() {
  const pending = () => new Promise<never>(() => {})
  return {
    labelValues: vi.fn(pending),
    labelNames: vi.fn(pending),
    query: vi.fn(pending),
  }
}

function viewerElement(objectKey = 'dash/forge') {
  return (
    <PromDashboardViewer
      objectInfo={{
        info: {
          case: 'worldObjectInfo',
          value: { objectKey, objectType: 'prom/dashboard' },
        },
      }}
      worldState={worldState}
    />
  )
}

function renderViewer() {
  return render(viewerElement())
}

describe('PromDashboardViewer', () => {
  beforeEach(() => {
    reads.calls = 0
    reads.path = '/'
    reads.handle = resource({ state: 'ready', handle: {} })
  })
  afterEach(cleanup)

  it('shows a failed targets read with its retry instead of waiting', () => {
    // The Dashboard arrived. The targets stream failed.
    reads.dash = resource({ panels: [] })
    reads.targets = resource(null, new Error('targets stream closed'))
    renderViewer()

    // The failure shows with the targets' retry, not a skeleton.
    expect(
      screen.getByText('Could not read the Dashboard: targets stream closed'),
    ).toBeDefined()
    expect(screen.queryByText('Loading the Dashboard')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(reads.targets.retry).toHaveBeenCalledTimes(1)
  })

  it('keeps the read records under a later targets failure, claiming nothing empty', () => {
    // Both records arrived, then the targets stream failed past its backoff.
    // The kept target last scraped at scrapedMs.
    const scrapedMs = Date.UTC(2026, 10, 14, 11, 30)
    reads.dash = resource({ panels: [] })
    reads.targets = resource(
      null,
      new Error('targets stream closed'),
      false,
      new Map([
        ['target/forge', { status: { lastScrapeMs: BigInt(scrapedMs) } }],
      ]),
    )
    renderViewer()

    // The kept target is drawn: its last scrape dates the Dashboard.
    expect(screen.getByText(`Updated ${formatClock(scrapedMs)}`)).toBeDefined()

    // The failure is a notice with Retry. The empty states stay unclaimed.
    expect(
      screen.getByText('Could not read the Dashboard: targets stream closed'),
    ).toBeDefined()
    expect(
      screen.queryByText('No Scrape targets in this Space yet.'),
    ).toBeNull()
    expect(screen.queryByText('This Dashboard has no panels.')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(reads.targets.retry).toHaveBeenCalledTimes(1)
  })

  it('keeps an open draft under a lost handle, offering no Save', () => {
    // A writer opens the new panel editor and types a title.
    container.canDeleteObjects = true
    reads.dash = resource({ panels: [] })
    reads.targets = resource(new Map([['target/forge', {}]]))
    const view = renderViewer()
    fireEvent.click(screen.getByRole('button', { name: 'Add panel' }))
    fireEvent.change(screen.getByLabelText('Title'), {
      target: { value: 'Load' },
    })
    expect(screen.getByRole('button', { name: 'Save' })).toBeDefined()

    // The handle watch fails past its backoff, failing both record watches
    // over their last records.
    const lost = new Error('plugin stream closed')
    reads.handle = resource(null, lost)
    reads.dash = resource(null, lost, false, { panels: [] })
    reads.targets = resource(null, lost, false, new Map([['target/forge', {}]]))
    view.rerender(viewerElement())

    // The draft stays. Save is withheld and the notice says why.
    expect((screen.getByLabelText('Title') as HTMLInputElement).value).toBe(
      'Load',
    )
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
    expect(
      screen.getByText('Could not read the Dashboard: plugin stream closed'),
    ).toBeDefined()

    // The held handle never crosses to another Dashboard.
    view.rerender(viewerElement('dash/other'))
    expect(screen.queryByLabelText('Title')).toBeNull()
    container.canDeleteObjects = false
  })

  it('keeps an open draft through a handle Retry and the handle returning', async () => {
    // A writer opens the new panel editor on the first handle and types.
    container.canDeleteObjects = true
    const first = promHandle()
    reads.handle = resource({ state: 'ready', handle: first })
    reads.dash = resource({ panels: [] })
    reads.targets = resource(new Map([['target/forge', {}]]))
    const view = renderViewer()

    // The writer types a title. Count the suggestion queries so far.
    fireEvent.click(screen.getByRole('button', { name: 'Add panel' }))
    fireEvent.change(screen.getByLabelText('Title'), {
      target: { value: 'Load' },
    })
    const firstQueries = first.labelValues.mock.calls.length

    // The handle fails, then its Retry reloads it. The record watches stay
    // failed over their last records until the next handle's watches yield.
    const lost = new Error('plugin stream closed')
    const kept = (last: unknown) => resource(null, lost, false, last)
    reads.handle = resource(null, lost)
    reads.dash = kept({ panels: [] })
    reads.targets = kept(new Map([['target/forge', {}]]))
    view.rerender(viewerElement())
    reads.handle = resource(null, null, true)
    view.rerender(viewerElement())

    // The draft stays under the reload, Save is withheld, and typing a
    // selector runs no suggestion query on the released handle.
    expect((screen.getByLabelText('Title') as HTMLInputElement).value).toBe(
      'Load',
    )
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
    const expr = screen.getByLabelText('Expression') as HTMLTextAreaElement
    fireEvent.change(expr, { target: { value: 'up{j', selectionStart: 4 } })
    await act(async () => {})
    expect(first.labelValues.mock.calls.length).toBe(firstQueries)
    expect(first.labelNames).not.toHaveBeenCalled()

    // The next handle arrives, then its record watches yield.
    const next = promHandle()
    reads.handle = resource({ state: 'ready', handle: next })
    view.rerender(viewerElement())
    reads.dash = resource({ panels: [] })
    reads.targets = resource(new Map([['target/forge', {}]]))
    view.rerender(viewerElement())

    // The draft is still open, Save returns, and suggestions query the
    // next handle.
    expect((screen.getByLabelText('Title') as HTMLInputElement).value).toBe(
      'Load',
    )
    await act(async () => {})
    expect(screen.getByRole('button', { name: 'Save' })).toBeDefined()
    expect(next.labelValues).toHaveBeenCalled()
    container.canDeleteObjects = false
  })

  it('withholds Save while the handle watch waits to reconnect over its released handle', () => {
    // A writer opens the new panel editor on the live handle and types.
    container.canDeleteObjects = true
    const first = { ...promHandle(), released: false }
    reads.handle = resource({ state: 'ready', handle: first })
    reads.dash = resource({ panels: [] })
    reads.targets = resource(new Map([['target/forge', {}]]))
    const view = renderViewer()

    // The writer types a title, and Save is offered on the live handle.
    fireEvent.click(screen.getByRole('button', { name: 'Add panel' }))
    fireEvent.change(screen.getByLabelText('Title'), {
      target: { value: 'Load' },
    })
    expect(screen.getByRole('button', { name: 'Save' })).toBeDefined()

    // The watch's stream fails before its backoff cap: it released the
    // handle and waits to reconnect, still reporting the ready state.
    first.released = true
    reads.handle = resource({ state: 'ready', handle: first }, null, true)
    view.rerender(viewerElement())

    // The draft stays and Save is withheld until the next handle arrives.
    expect((screen.getByLabelText('Title') as HTMLInputElement).value).toBe(
      'Load',
    )
    expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
    container.canDeleteObjects = false
  })

  it('keeps a panel answer when the range changes under a lost handle', async () => {
    // A value panel answers on the live handle.
    const handle = {
      ...promHandle(),
      query: vi.fn(async () => ({
        resultType: ResultType.VECTOR,
        series: [{ labels: {}, samples: [{ timeMs: 1n, value: 42 }] }],
      })),
    }
    const panels = [
      { id: 'p1', title: 'Load', expr: 'up', kind: PanelKind.VALUE },
    ]
    reads.handle = resource({ state: 'ready', handle })
    reads.dash = resource({ panels })
    reads.targets = resource(new Map([['target/forge', {}]]))
    const view = renderViewer()

    // The answer arrives and is drawn.
    await act(async () => {})
    expect(screen.getByText('42')).toBeDefined()
    const queries = handle.query.mock.calls.length

    // The handle watch fails over its last records, and the reader picks
    // another range while the handle is lost.
    const lost = new Error('plugin stream closed')
    reads.handle = resource(null, lost)
    reads.dash = resource(null, lost, false, { panels })
    reads.targets = resource(null, lost, false, new Map([['target/forge', {}]]))
    reads.path = '/6h'
    view.rerender(viewerElement())
    await act(async () => {})

    // The answer stays drawn under the failure and no query ran.
    expect(screen.getByText('42')).toBeDefined()
    expect(handle.query.mock.calls.length).toBe(queries)
  })

  it('keeps a panel answer through reruns on target commits and a failed rerun', async () => {
    // A value panel answers 42, then its reruns hang, then one fails.
    let next: () => Promise<unknown> = async () => ({
      resultType: ResultType.VECTOR,
      series: [{ labels: {}, samples: [{ timeMs: 1n, value: 42 }] }],
    })
    const handle = { ...promHandle(), query: vi.fn(() => next()) }
    const panels = [
      { id: 'p1', title: 'Load', expr: 'up', kind: PanelKind.VALUE },
    ]
    reads.handle = resource({ state: 'ready', handle })
    reads.dash = resource({ panels })
    reads.targets = resource(new Map([['target/forge', {}]]))
    const view = renderViewer()
    await act(async () => {})
    expect(screen.getByText('42')).toBeDefined()

    // A scrape commit yields a new target set, rerunning the query. The
    // answer stays drawn while the rerun loads.
    next = () => new Promise<never>(() => {})
    reads.targets = resource(new Map([['target/forge', {}]]))
    view.rerender(viewerElement())
    await act(async () => {})
    expect(handle.query.mock.calls.length).toBe(2)
    expect(screen.getByText('42')).toBeDefined()

    // The next rerun fails: the answer stays, noted with the failure.
    next = async () => {
      throw new Error('engine restarting')
    }
    reads.targets = resource(new Map([['target/forge', {}]]))
    view.rerender(viewerElement())
    await act(async () => {})
    expect(screen.getByText('42')).toBeDefined()
    expect(
      screen.getByText('The latest refresh failed: engine restarting'),
    ).toBeDefined()
  })

  it('waits while either record has not arrived', () => {
    // The targets are still on their first read.
    reads.dash = resource({ panels: [] })
    reads.targets = resource(null, null, true)
    renderViewer()

    expect(screen.getByText('Loading the Dashboard')).toBeDefined()
  })

  it('reads panel titles from the World while no plugin serves the Dashboard', () => {
    // No handler serves the Dashboard here; the World holds its panels.
    reads.handle = resource({ state: 'no-handler' })
    reads.dash = resource({
      panels: [
        { id: 'p1', title: 'CPU busy', kind: PanelKind.CHART },
        { id: 'p2', title: 'Disk read', kind: PanelKind.CHART },
      ],
    })
    renderViewer()

    // The browser-only note shows over the titles and the time range.
    expect(
      screen.getByText(
        'Metrics queries run on a desktop Device. Open this Space in the Spacewave desktop app to see these panels.',
      ),
    ).toBeDefined()
    expect(screen.getByRole('heading', { name: 'CPU busy' })).toBeDefined()
    expect(screen.getByRole('heading', { name: 'Disk read' })).toBeDefined()
    expect(screen.getByRole('group', { name: 'Time range' })).toBeDefined()
  })

  it('keeps the desktop waiting line one row tall over the panel titles', () => {
    // A desktop Device whose metrics plugin is still starting.
    runtime.isDesktop = true
    reads.handle = resource({ state: 'no-handler' })
    reads.dash = resource({
      panels: [{ id: 'p1', title: 'CPU busy', kind: PanelKind.CHART }],
    })
    renderViewer()

    // The waiting line stands alone, with no skeleton rows filling the pane,
    // and the panel title follows it.
    const status = screen.getByRole('status')
    expect(status.tagName).toBe('P')
    expect(status.textContent).toBe('Loading the metrics plugin')
    expect(screen.getByRole('heading', { name: 'CPU busy' })).toBeDefined()
    runtime.isDesktop = false
  })

  it('notes how old the samples are offline and withholds writes', () => {
    // A writer's Dashboard with a panel and a target that last scraped at
    // scrapedMs, read while this Device is offline.
    const scrapedMs = Date.UTC(2026, 10, 14, 21, 14)
    container.canDeleteObjects = true
    const offline = vi.spyOn(navigator, 'onLine', 'get').mockReturnValue(false)
    reads.dash = resource({
      panels: [{ id: 'p1', title: 'Load', expr: 'up', kind: PanelKind.CHART }],
    })
    reads.targets = resource(
      new Map([
        ['target/forge', { status: { lastScrapeMs: BigInt(scrapedMs) } }],
      ]),
    )
    reads.handle = resource({ state: 'ready', handle: promHandle() })
    renderViewer()

    // The header notes the synced samples, and no write is offered.
    expect(
      screen.getByText(
        `Offline: showing samples synced until ${formatClock(scrapedMs)}`,
      ),
    ).toBeDefined()
    expect(screen.queryByRole('button', { name: 'Add panel' })).toBeNull()
    offline.mockRestore()
    container.canDeleteObjects = false
  })
})
