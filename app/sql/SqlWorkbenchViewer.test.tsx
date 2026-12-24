import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { WorkbenchTabKind } from '@s4wave/sdk/sql/workbench/workbench.pb.js'

class FakeWorkbench {
  public readonly id = 1
  public removed: string[] = []
  public layouts: unknown[] = []
  constructor(private readonly state: unknown) {}
  getWorkbench(): Promise<{ workbench: unknown }> {
    return Promise.resolve({ workbench: this.state })
  }
  public removeError: Error | null = null
  removePin(key: string): Promise<void> {
    if (this.removeError) return Promise.reject(this.removeError)
    this.removed.push(key)
    return Promise.resolve()
  }
  setLayout(tabs: unknown, layout: unknown): Promise<void> {
    this.layouts.push({ tabs, layout })
    return Promise.resolve()
  }
}

let fakeWorkbench: FakeWorkbench

vi.mock('@s4wave/web/hooks/useAccessTypedHandle.js', () => ({
  useAccessTypedHandle: () => ({
    value: fakeWorkbench,
    loading: false,
    error: null,
    retry: vi.fn(),
  }),
}))

vi.mock('@s4wave/web/object/object.js', () => ({
  getObjectKey: () => 'sql/workbench',
}))

vi.mock('@s4wave/web/object/ObjectViewer.js', () => ({
  ObjectViewer: ({
    objectInfo,
  }: {
    objectInfo: { info?: { value?: { objectKey?: string } } }
  }) => <div data-testid="embedded">{objectInfo?.info?.value?.objectKey}</div>,
}))

import { SqlWorkbenchViewer } from './SqlWorkbenchViewer.js'

function renderViewer() {
  return render(<SqlWorkbenchViewer objectInfo={{}} worldState={{} as never} />)
}

describe('SqlWorkbenchViewer', () => {
  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
  })

  it('renders the target db sidebar, pins, and the active tab content', async () => {
    fakeWorkbench = new FakeWorkbench({
      targetDbObjectKey: 'sql/db',
      pinnedQueryObjectKeys: ['sql/db/query/1'],
      openTabs: [
        {
          tabId: 'query:sql/db/query/1',
          objectKey: 'sql/db/query/1',
          kind: WorkbenchTabKind.QUERY,
          title: '1',
        },
      ],
      layout: { activeTabId: 'query:sql/db/query/1' },
    })
    renderViewer()

    await waitFor(() =>
      expect(screen.getAllByTestId('embedded').length).toBeGreaterThan(0),
    )
    // Both the sidebar db tree and the active tab embed an ObjectViewer.
    const embedded = screen
      .getAllByTestId('embedded')
      .map((el) => el.textContent)
    expect(embedded).toContain('sql/db')
    expect(embedded).toContain('sql/db/query/1')
  })

  it('unpins a query through the handle', async () => {
    fakeWorkbench = new FakeWorkbench({
      targetDbObjectKey: 'sql/db',
      pinnedQueryObjectKeys: ['sql/db/query/1'],
      openTabs: [],
      layout: {},
    })
    const user = userEvent.setup()
    renderViewer()

    await waitFor(() =>
      expect(screen.getByTitle('sql/db/query/1')).toBeTruthy(),
    )
    await user.click(screen.getByLabelText('Unpin 1'))
    await waitFor(() =>
      expect(fakeWorkbench.removed).toEqual(['sql/db/query/1']),
    )
  })

  it('shows a failed change as an alert notice', async () => {
    fakeWorkbench = new FakeWorkbench({
      targetDbObjectKey: 'sql/db',
      pinnedQueryObjectKeys: ['sql/db/query/1'],
      openTabs: [],
      layout: {},
    })
    fakeWorkbench.removeError = new Error('permission denied')
    const user = userEvent.setup()
    renderViewer()

    await waitFor(() =>
      expect(screen.getByTitle('sql/db/query/1')).toBeTruthy(),
    )
    await user.click(screen.getByLabelText('Unpin 1'))
    await waitFor(() =>
      expect(screen.getByTestId('sql-workbench-error').textContent).toBe(
        "Your change to the workbench didn't save: permission denied",
      ),
    )
    expect(
      screen.getByRole('heading', { name: /Pinned queries/ }).textContent,
    ).toBe('Pinned queries1')
  })

  it('opens a pinned query as a persisted tab', async () => {
    fakeWorkbench = new FakeWorkbench({
      targetDbObjectKey: 'sql/db',
      pinnedQueryObjectKeys: ['sql/db/query/1'],
      openTabs: [],
      layout: {},
    })
    const user = userEvent.setup()
    renderViewer()

    await waitFor(() =>
      expect(screen.getByTitle('sql/db/query/1')).toBeTruthy(),
    )
    await user.click(screen.getByTitle('sql/db/query/1'))
    await waitFor(() => expect(fakeWorkbench.layouts.length).toBeGreaterThan(0))
  })
})
