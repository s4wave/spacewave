import { useEffect, useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { KvKeyEntry } from '@s4wave/sdk/kv/kv.js'

// FakeKvStore is an in-memory KvStore stand-in driving the viewer through the
// same handle API the real SDK handle exposes.
class FakeKvStore {
  public readonly id = 1
  private readonly store = new Map<string, Uint8Array>()
  public failNextWrite = false
  public setCalls = 0
  public deleteCalls = 0

  constructor(seed: Record<string, string>) {
    const encoder = new TextEncoder()
    for (const [key, value] of Object.entries(seed)) {
      this.store.set(key, encoder.encode(value))
    }
  }

  scanKeys(): Promise<KvKeyEntry[]> {
    const encoder = new TextEncoder()
    return Promise.resolve(
      [...this.store.entries()].map(([key, value]) => ({
        key: encoder.encode(key),
        byteLength: value.length,
      })),
    )
  }

  get(key: Uint8Array): Promise<{ data: Uint8Array; found: boolean }> {
    const label = new TextDecoder().decode(key)
    const data = this.store.get(label)
    return Promise.resolve({
      data: data ?? new Uint8Array(),
      found: data != null,
    })
  }

  async withTransaction<T>(
    _write: boolean,
    fn: (tx: FakeTx) => Promise<T>,
  ): Promise<T> {
    if (this.failNextWrite) {
      this.failNextWrite = false
      throw new Error('transaction failed')
    }
    return fn(new FakeTx(this))
  }

  setKey(key: Uint8Array, value: Uint8Array) {
    this.setCalls++
    this.store.set(new TextDecoder().decode(key), value)
  }

  deleteKey(key: Uint8Array) {
    this.deleteCalls++
    this.store.delete(new TextDecoder().decode(key))
  }
}

class FakeTx {
  constructor(private readonly owner: FakeKvStore) {}
  set(key: Uint8Array, value: Uint8Array): Promise<void> {
    this.owner.setKey(key, value)
    return Promise.resolve()
  }
  delete(key: Uint8Array): Promise<void> {
    this.owner.deleteKey(key)
    return Promise.resolve()
  }
}

let fakeStore: FakeKvStore

const handleResource = () => ({
  value: fakeStore,
  loading: false,
  error: null,
  retry: vi.fn(),
})

// useResourceMock runs the async factory against the fake handle and re-runs
// the factory when retry() is called, mirroring the real useResource hook.
function useResourceMock<P, T>(
  parent: { value: P | null },
  factory: (parent: P, signal: AbortSignal) => Promise<T>,
  _deps: unknown[],
) {
  const [value, setValue] = useState<T | null>(null)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<Error | null>(null)
  const [generation, setGeneration] = useState(0)
  const parentValue = parent.value

  useEffect(() => {
    let cancelled = false
    if (parentValue == null) return
    setLoading(true)
    setError(null)
    factory(parentValue, new AbortController().signal).then(
      (result) => {
        if (cancelled) return
        setValue(result)
        setLoading(false)
      },
      (err: unknown) => {
        if (cancelled) return
        setError(err instanceof Error ? err : new Error(String(err)))
        setLoading(false)
      },
    )
    return () => {
      cancelled = true
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [parentValue, generation])

  return { value, loading, error, retry: () => setGeneration((g) => g + 1) }
}

vi.mock('@s4wave/web/hooks/useAccessTypedHandle.js', () => ({
  useAccessTypedHandle: () => handleResource(),
}))

vi.mock('@aptre/bldr-sdk/hooks/useResource.js', () => ({
  useResource: (parent: never, factory: never, deps: never) =>
    useResourceMock(parent, factory, deps),
}))

vi.mock('@s4wave/web/object/object.js', () => ({
  getObjectKey: () => 'kv/test-store',
}))

import { KvStoreViewer } from './KvStoreViewer.js'

function renderViewer() {
  return render(<KvStoreViewer objectInfo={{}} worldState={{} as never} />)
}

describe('KvStoreViewer', () => {
  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
  })

  it('renders the watched key list with byte lengths', async () => {
    fakeStore = new FakeKvStore({ alpha: 'hi', beta: 'longer-value' })
    renderViewer()

    await waitFor(() => expect(screen.getByTitle('alpha')).toBeTruthy())
    expect(screen.getByTitle('beta')).toBeTruthy()
    expect(screen.getByText('2 B')).toBeTruthy()
    expect(screen.getByText('12 B')).toBeTruthy()
    expect(screen.getByText('2 keys')).toBeTruthy()
  })

  it('filters by prefix and sorts by the key header', async () => {
    fakeStore = new FakeKvStore({ apple: 'a', apricot: 'b', banana: 'c' })
    const user = userEvent.setup()
    renderViewer()

    await waitFor(() => expect(screen.getByTitle('apple')).toBeTruthy())

    await user.type(screen.getByLabelText('Show keys starting with'), 'ap')
    expect(screen.queryByTitle('banana')).toBeNull()
    expect(screen.getByTitle('apple')).toBeTruthy()
    expect(screen.getByTitle('apricot')).toBeTruthy()

    const keyRows = () => screen.getAllByRole('row').map((el) => el.textContent)
    expect(keyRows()[0]).toContain('apple')
    await user.click(screen.getByRole('button', { name: 'Key' }))
    expect(keyRows()[0]).toContain('apricot')

    // A prefix no key starts with says so in its own words.
    await user.type(screen.getByLabelText('Show keys starting with'), 'z')
    expect(screen.getByText('No matching keys')).toBeTruthy()
    expect(screen.getByText('No keys start with “apz”.')).toBeTruthy()
  })

  it('words an empty store plainly', async () => {
    fakeStore = new FakeKvStore({})
    renderViewer()

    await waitFor(() => expect(screen.getByText('No keys yet')).toBeTruthy())
    expect(screen.getByText('Press New Key to add the first one.')).toBeTruthy()
  })

  it('shows the selected value with the detail pane and auto-detected mode', async () => {
    fakeStore = new FakeKvStore({ doc: '{"a":1}' })
    const user = userEvent.setup()
    renderViewer()

    await waitFor(() => expect(screen.getByTitle('doc')).toBeTruthy())
    await user.click(screen.getByRole('row'))

    const editor = await screen.findByLabelText('Key value')
    await waitFor(() =>
      expect((editor as HTMLTextAreaElement).value).toContain('"a": 1'),
    )
    expect(
      screen.getByRole('radio', { name: 'JSON' }).getAttribute('aria-checked'),
    ).toBe('true')
    expect(
      screen.getByRole('radiogroup', { name: 'Show value as' }),
    ).toBeTruthy()
  })

  it('offers JSON only for a value that is valid JSON', async () => {
    // Select a plain text value.
    fakeStore = new FakeKvStore({ note: 'plain words' })
    const user = userEvent.setup()
    renderViewer()
    await waitFor(() => expect(screen.getByTitle('note')).toBeTruthy())
    await user.click(screen.getByRole('row'))
    await screen.findByLabelText('Key value')

    // JSON cannot be chosen and says why; Hex still shows the bytes.
    const json = screen.getByRole('radio', { name: 'JSON' })
    expect(json).toHaveProperty('disabled', true)
    expect(json.getAttribute('title')).toBe("This value isn't valid JSON")
    await user.click(screen.getByRole('radio', { name: 'Hex' }))
    expect(screen.getByLabelText('Key value')).toHaveProperty(
      'value',
      '70 6c 61 69 6e 20 77 6f 72 64 73',
    )
  })

  it('explains a draft that does not parse in plain words', async () => {
    fakeStore = new FakeKvStore({ bin: 'ab' })
    const user = userEvent.setup()
    renderViewer()
    await waitFor(() => expect(screen.getByTitle('bin')).toBeTruthy())
    await user.click(screen.getByRole('row'))
    await screen.findByLabelText('Key value')

    await user.click(screen.getByRole('radio', { name: 'Hex' }))
    const editor = screen.getByLabelText('Key value')
    await user.clear(editor)
    await user.type(editor, 'abc')

    expect(screen.getByText('Hex needs an even number of digits.')).toBeTruthy()
    expect(editor.getAttribute('aria-invalid')).toBe('true')
    expect(screen.getByRole('button', { name: 'Save' })).toHaveProperty(
      'disabled',
      true,
    )
  })

  it('creates a key through a write transaction', async () => {
    fakeStore = new FakeKvStore({})
    const user = userEvent.setup()
    renderViewer()

    await waitFor(() =>
      expect(screen.getByText('Select a key to see its value.')).toBeTruthy(),
    )
    await user.click(screen.getByRole('button', { name: 'New Key' }))
    expect(screen.getByRole('heading', { name: 'New key' })).toBeTruthy()
    await user.type(screen.getByLabelText('New key'), 'fresh')
    await user.type(screen.getByLabelText('New key value'), 'value')
    await user.click(screen.getByRole('button', { name: 'Add key' }))

    await waitFor(() => expect(fakeStore.setCalls).toBe(1))
    await waitFor(() =>
      expect(
        screen.getAllByTitle('fresh').some((el) => el.closest('[role="row"]')),
      ).toBe(true),
    )
  })

  it('updates a key with dirty tracking and save', async () => {
    fakeStore = new FakeKvStore({ name: 'old' })
    const user = userEvent.setup()
    renderViewer()

    await waitFor(() => expect(screen.getByTitle('name')).toBeTruthy())
    await user.click(screen.getByRole('row'))

    const editor = await screen.findByLabelText('Key value')
    expect(screen.getByRole('button', { name: 'Save' })).toHaveProperty(
      'disabled',
      true,
    )
    await user.clear(editor)
    await user.type(editor, 'new')
    expect(screen.getByRole('button', { name: 'Save' })).toHaveProperty(
      'disabled',
      false,
    )
    await user.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(fakeStore.setCalls).toBe(1))
  })

  it('deletes a key behind a confirm affordance', async () => {
    fakeStore = new FakeKvStore({ gone: 'x' })
    const user = userEvent.setup()
    renderViewer()

    await waitFor(() => expect(screen.getByTitle('gone')).toBeTruthy())
    await user.click(screen.getByRole('row'))
    await screen.findByLabelText('Key value')

    await user.click(screen.getByRole('button', { name: 'Delete' }))
    expect(screen.getByText('Delete this key?')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: 'Delete key' }))

    await waitFor(() => expect(fakeStore.deleteCalls).toBe(1))
  })

  it('names a failed delete as a delete, not a save', async () => {
    fakeStore = new FakeKvStore({ kept: 'x' })
    fakeStore.failNextWrite = true
    const user = userEvent.setup()
    renderViewer()

    await waitFor(() => expect(screen.getByTitle('kept')).toBeTruthy())
    await user.click(screen.getByRole('row'))
    await screen.findByLabelText('Key value')
    await user.click(screen.getByRole('button', { name: 'Delete' }))
    await user.click(screen.getByRole('button', { name: 'Delete key' }))

    const notice = await screen.findByTestId('kv-write-error')
    expect(notice.textContent).toBe(
      "The key wasn't deleted: transaction failed",
    )
    expect(notice.getAttribute('role')).toBe('alert')
    expect(fakeStore.deleteCalls).toBe(0)
  })

  it('shows a failed create as a notice above the form', async () => {
    fakeStore = new FakeKvStore({})
    fakeStore.failNextWrite = true
    const user = userEvent.setup()
    renderViewer()

    await waitFor(() => expect(screen.getByText('No keys yet')).toBeTruthy())
    await user.click(screen.getByRole('button', { name: 'New Key' }))
    await user.type(screen.getByLabelText('New key'), 'fresh')
    await user.click(screen.getByRole('button', { name: 'Add key' }))

    const notice = await screen.findByTestId('kv-write-error')
    expect(notice.textContent).toBe("The key wasn't added: transaction failed")
    expect(notice.getAttribute('data-tone')).toBe('alert')
    expect(screen.getByLabelText('New key')).toHaveProperty('value', 'fresh')
  })

  it('shows a failed value read as a notice with Retry', async () => {
    fakeStore = new FakeKvStore({ lost: 'x' })
    vi.spyOn(fakeStore, 'get').mockRejectedValueOnce(new Error('gone away'))
    const user = userEvent.setup()
    renderViewer()

    await waitFor(() => expect(screen.getByTitle('lost')).toBeTruthy())
    await user.click(screen.getByRole('row'))

    const notice = await screen.findByTestId('kv-read-error')
    expect(notice.textContent).toContain(
      "Couldn't load this key's value: gone away",
    )
    await user.click(screen.getByRole('button', { name: 'Retry' }))
    await screen.findByLabelText('Key value')
    expect(screen.queryByTestId('kv-read-error')).toBeNull()
  })

  it('closes the create form when a key is selected, through its delete', async () => {
    fakeStore = new FakeKvStore({ gone: 'x' })
    const user = userEvent.setup()
    renderViewer()

    await waitFor(() => expect(screen.getByTitle('gone')).toBeTruthy())
    await user.click(screen.getByRole('button', { name: 'New Key' }))
    expect(screen.getByLabelText('New key')).toBeTruthy()

    await user.click(screen.getByRole('row'))
    await screen.findByLabelText('Key value')
    await user.click(screen.getByRole('button', { name: 'Delete' }))
    await user.click(screen.getByRole('button', { name: 'Delete key' }))

    await waitFor(() =>
      expect(screen.getByText('Select a key to see its value.')).toBeTruthy(),
    )
    expect(screen.queryByLabelText('New key')).toBeNull()
  })

  it('keeps the create draft when every key is selected', async () => {
    // Show two keys.
    fakeStore = new FakeKvStore({ alpha: 'a', beta: 'b' })
    const user = userEvent.setup()
    renderViewer()

    // Start a key and type a draft name.
    await waitFor(() => expect(screen.getByTitle('beta')).toBeTruthy())
    await user.click(screen.getByRole('button', { name: 'New Key' }))
    await user.type(screen.getByLabelText('New key'), 'draft')

    // Ctrl+A in the key list selects both keys, so no single key is selected.
    screen.getAllByRole('row')[0].closest<HTMLElement>('[tabindex]')?.focus()
    await user.keyboard('{Control>}a{/Control}')
    await waitFor(() =>
      expect(
        screen
          .getAllByRole('row')
          .filter((row) => row.getAttribute('aria-selected') === 'true'),
      ).toHaveLength(2),
    )

    // The form and its draft stay.
    expect(screen.getByLabelText('New key')).toHaveProperty('value', 'draft')
  })

  it('surfaces an inline error when a write transaction fails', async () => {
    fakeStore = new FakeKvStore({ name: 'old' })
    fakeStore.failNextWrite = true
    const user = userEvent.setup()
    renderViewer()

    await waitFor(() => expect(screen.getByTitle('name')).toBeTruthy())
    await user.click(screen.getByRole('row'))
    const editor = await screen.findByLabelText('Key value')
    await user.clear(editor)
    await user.type(editor, 'new')
    await user.click(screen.getByRole('button', { name: 'Save' }))

    await waitFor(() =>
      expect(
        screen.getByText("Your change didn't save: transaction failed"),
      ).toBeTruthy(),
    )
    expect(screen.getByTestId('kv-write-error').getAttribute('role')).toBe(
      'alert',
    )
    expect(fakeStore.setCalls).toBe(0)

    // Selecting the key again mounts a fresh editor, so the error leaves.
    await user.keyboard('{Control>}')
    await user.click(screen.getByRole('row'))
    await user.keyboard('{/Control}')
    await user.click(screen.getByRole('row'))
    await screen.findByLabelText('Key value')
    expect(screen.queryByTestId('kv-write-error')).toBeNull()
  })

  it('shows a retryable error state when the key list fails to load', async () => {
    // Use a store whose key scan fails.
    fakeStore = new FakeKvStore({})
    vi.spyOn(fakeStore, 'scanKeys').mockRejectedValue(new Error('boom'))
    renderViewer()

    // The failed read shows its error with a retry.
    await waitFor(() =>
      expect(
        screen.getByText("Couldn't load the keys in this store: boom"),
      ).toBeTruthy(),
    )
    expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy()
  })
})
