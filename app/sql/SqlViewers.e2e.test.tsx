import { useEffect, useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { page, userEvent } from 'vitest/browser'
import { cleanup, render } from 'vitest-browser-react'

import '@s4wave/web/style/app.css'

import { WorkbenchTabKind } from '@s4wave/sdk/sql/workbench/workbench.pb.js'

// longDbKey is a database key with no break points, the worst case for the
// narrow target field and the workbench bar.
const longDbKey = 'sql/inventory-warehouse-east-replica-without-any-spaces'

// fakeQuery is a saved query whose run fails with the engine's own words.
const fakeQuery = {
  id: 1,
  getQueryText() {
    return Promise.resolve({
      sqlText:
        'SELECT name, quantity FROM inventory_items_with_a_long_table_name WHERE quantity < ?',
      dialectHint: 'mysql',
      targetDbObjectKey: longDbKey,
      parameters: [],
    })
  },
  setQueryText() {
    return Promise.resolve()
  },
  setParameters() {
    return Promise.resolve()
  },
  run() {
    return Promise.resolve({
      resultObjectKey: '',
      error:
        "Table 'inventory.inventory_items_with_a_long_table_name' doesn't exist",
    })
  },
}

// fakeWorkbench is a workbench with a pinned query open in a tab.
const fakeWorkbench = {
  id: 2,
  getWorkbench() {
    return Promise.resolve({
      workbench: {
        targetDbObjectKey: longDbKey,
        pinnedQueryObjectKeys: [`${longDbKey}/query/low-stock-report`],
        openTabs: [
          {
            tabId: 'query:low-stock',
            objectKey: `${longDbKey}/query/low-stock-report`,
            kind: WorkbenchTabKind.QUERY,
            title: 'low-stock-report',
          },
        ],
        layout: { activeTabId: 'query:low-stock' },
      },
    })
  },
  setLayout() {
    return Promise.reject(new Error('the workbench is read-only here'))
  },
  removePin() {
    return Promise.resolve()
  },
}

// useResourceMock runs the factory once against the fake handle.
function useResourceMock<P, T>(
  parent: { value: P | null },
  factory: (parent: P, signal: AbortSignal) => Promise<T>,
) {
  const [value, setValue] = useState<T | null>(null)
  const parentValue = parent.value
  useEffect(() => {
    if (parentValue == null) return
    void factory(parentValue, new AbortController().signal).then(setValue)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [parentValue])
  return { value, loading: value == null, error: null, retry: () => {} }
}

vi.mock('@s4wave/web/hooks/useAccessTypedHandle.js', () => ({
  useAccessTypedHandle: (
    _world: never,
    _key: string,
    HandleClass: { name: string },
  ) => ({
    value: HandleClass?.name === 'SqlWorkbench' ? fakeWorkbench : fakeQuery,
    loading: false,
    error: null,
    retry: () => {},
  }),
}))

vi.mock('@aptre/bldr-sdk/hooks/useResource.js', () => ({
  useResource: (parent: never, factory: never) =>
    useResourceMock(parent, factory),
}))

vi.mock('@s4wave/web/object/object.js', () => ({
  getObjectKey: () => 'sql/test',
}))

vi.mock('@s4wave/web/object/ObjectViewer.js', () => ({
  ObjectViewer: ({
    objectInfo,
  }: {
    objectInfo: { info?: { value?: { objectKey?: string } } }
  }) => (
    <div className="text-xs break-all">
      {objectInfo?.info?.value?.objectKey}
    </div>
  ),
}))

import { SqlQueryViewer } from './SqlQueryViewer.js'
import { SqlWorkbenchViewer } from './SqlWorkbenchViewer.js'

// expectNoOverflow checks that nothing inside root passes its right edge and
// that no element scrolls sideways. A truncation that clips its text on
// purpose is not a scroll.
function expectNoOverflow(root: HTMLElement) {
  const edge = root.getBoundingClientRect().right
  const over = [...root.querySelectorAll<HTMLElement>('*')]
    .filter((el) => el.getBoundingClientRect().right > edge + 1)
    .map((el) => `<${el.tagName}> ${(el.textContent ?? '').slice(0, 40)}`)
  expect(over).toEqual([])
  const sideways = [...root.querySelectorAll<HTMLElement>('*')]
    .filter((el) => {
      const style = getComputedStyle(el)
      const clipped =
        style.textOverflow === 'ellipsis' ||
        style.overflowX === 'hidden' ||
        style.overflowX === 'clip'
      return !clipped && el.scrollWidth - el.clientWidth > 1
    })
    .map(
      (el) =>
        `<${el.tagName} class="${el.className}"> ${el.scrollWidth}/${el.clientWidth}`,
    )
  expect(sideways).toEqual([])
}

describe('SQL viewers at 360px', () => {
  afterEach(cleanup)

  it('wraps the query editor, its parameters and notices without overflow', async () => {
    // Render the query editor in a phone-width pane.
    await page.viewport(360, 720)
    const screen = await render(
      <div className="viewer-pane bg-background-primary h-180 w-90">
        <SqlQueryViewer objectInfo={{}} worldState={{} as never} />
      </div>,
    )
    await expect.element(page.getByLabelText('Query text')).toBeVisible()

    // Run the query, which fails, then add a parameter the editor can't read.
    await page.getByRole('button', { name: 'Run' }).click()
    await expect.element(page.getByTestId('sql-query-error')).toBeVisible()
    await page.getByRole('button', { name: 'Add parameter' }).click()
    await userEvent.selectOptions(
      page.getByLabelText('Parameter 1 type'),
      'blob',
    )
    await userEvent.fill(page.getByLabelText('Parameter 1 value'), 'abc')
    await expect
      .element(page.getByTestId('sql-query-param-error'))
      .toBeVisible()

    // Nothing passes the pane edge.
    const root = screen.container.firstElementChild as HTMLElement
    expectNoOverflow(root)
    await page.screenshot({ path: '__screenshots__/sql/narrow-360-query.png' })
    await screen.unmount()
  })

  it('stacks the workbench sidebar above its tabs without overflow', async () => {
    // Render the workbench in a phone-width pane.
    await page.viewport(360, 720)
    const screen = await render(
      <div className="viewer-pane bg-background-primary h-180 w-90">
        <SqlWorkbenchViewer objectInfo={{}} worldState={{} as never} />
      </div>,
    )
    await expect
      .element(page.getByRole('heading', { name: /Pinned queries/ }))
      .toBeVisible()

    // Open the pinned query, whose layout write fails.
    await page.getByTitle(`${longDbKey}/query/low-stock-report`).first().click()
    await expect.element(page.getByTestId('sql-workbench-error')).toBeVisible()

    // The sidebar spans the pane above the tabs, and nothing passes its edge.
    const root = screen.container.firstElementChild as HTMLElement
    const sidebar = page.getByTestId('sql-workbench-sidebar').element()
    expect(sidebar.getBoundingClientRect().width).toBeGreaterThan(300)
    expectNoOverflow(root)
    await page.screenshot({
      path: '__screenshots__/sql/narrow-360-workbench.png',
    })
    await screen.unmount()
  })
})
