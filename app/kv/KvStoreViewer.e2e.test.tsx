import { useEffect, useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { page, userEvent } from 'vitest/browser'
import { cleanup, render } from 'vitest-browser-react'

import '@s4wave/web/style/app.css'

import type { KvKeyEntry } from '@s4wave/sdk/kv/kv.js'

// longKey is a key with no break points, the worst case for a narrow header.
const longKey =
  'settings/notifications/very-long-preference-identifier-without-any-spaces'

// fakeStore is an in-memory store the viewer reads; its writes fail, so the
// write notice shows.
const fakeStore = {
  id: 1,
  values: new Map<string, string>([
    [longKey, '{"enabled":true,"channels":["email","push","sms"]}'],
    ['short', 'hi'],
  ]),
  scanKeys(): Promise<KvKeyEntry[]> {
    const encoder = new TextEncoder()
    return Promise.resolve(
      [...this.values.entries()].map(([key, value]) => ({
        key: encoder.encode(key),
        byteLength: value.length,
      })),
    )
  },
  get(key: Uint8Array) {
    const value = this.values.get(new TextDecoder().decode(key)) ?? ''
    return Promise.resolve({
      data: new TextEncoder().encode(value),
      found: true,
    })
  },
  withTransaction(): Promise<void> {
    return Promise.reject(
      new Error('write rejected by the storage volume for this space'),
    )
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
  useAccessTypedHandle: () => ({
    value: fakeStore,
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
  getObjectKey: () => 'kv/test-store',
}))

import { KvStoreViewer } from './KvStoreViewer.js'

// expectNoOverflow checks that nothing inside root passes its right edge and
// that no element scrolls sideways. A truncation that clips its text on
// purpose, with an ellipsis or the key list's middle cut, is not a scroll.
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

describe('KvStoreViewer at 360px', () => {
  afterEach(cleanup)

  it('wraps the key detail and its delete confirm without overflow', async () => {
    // Render the viewer in a phone-width pane.
    await page.viewport(360, 640)
    const screen = await render(
      <div className="viewer-pane bg-background-primary h-160 w-90">
        <KvStoreViewer objectInfo={{}} worldState={{} as never} />
      </div>,
    )

    // Select the long key and ask to delete it; the write fails.
    await page.getByTitle(longKey).first().click()
    await expect.element(page.getByLabelText('Key value')).toBeVisible()
    await page.getByRole('button', { name: 'Delete', exact: true }).click()
    await page.getByRole('button', { name: 'Delete key' }).click()
    await expect.element(page.getByTestId('kv-write-error')).toBeVisible()
    await page.getByRole('button', { name: 'Delete', exact: true }).click()
    await expect.element(page.getByText('Delete this key?')).toBeVisible()

    // The list stacks above the detail, so the value spans the pane, and
    // nothing passes the pane edge.
    const root = screen.container.firstElementChild as HTMLElement
    const editor = page.getByLabelText('Key value').element()
    expect(editor.getBoundingClientRect().width).toBeGreaterThan(300)
    expectNoOverflow(root)
    await page.screenshot({ path: '__screenshots__/kv/narrow-360-detail.png' })
    await screen.unmount()
  })

  it('wraps the new key form and its notice without overflow', async () => {
    // Render the viewer in a phone-width pane and open the form.
    await page.viewport(360, 640)
    const screen = await render(
      <div className="viewer-pane bg-background-primary h-160 w-90">
        <KvStoreViewer objectInfo={{}} worldState={{} as never} />
      </div>,
    )
    await page.getByRole('button', { name: 'New Key' }).click()

    // Fill in a key with a bad value, then a good one that fails to write.
    await userEvent.fill(
      page.getByLabelText('New key', { exact: true }),
      longKey,
    )
    await page.getByRole('radio', { name: 'Hex' }).nth(1).click()
    await userEvent.fill(page.getByLabelText('New key value'), 'abc')
    await expect
      .element(page.getByText('Hex needs an even number of digits.'))
      .toBeVisible()
    await userEvent.fill(page.getByLabelText('New key value'), 'ab cd')
    await page.getByRole('button', { name: 'Add key' }).click()
    await expect.element(page.getByTestId('kv-write-error')).toBeVisible()

    // Nothing passes the pane edge.
    const root = screen.container.firstElementChild as HTMLElement
    expectNoOverflow(root)
    await page.screenshot({ path: '__screenshots__/kv/narrow-360-create.png' })
    await screen.unmount()
  })
})
