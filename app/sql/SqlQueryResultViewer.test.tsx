import { useEffect, useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { SqlValue } from '@go/github.com/s4wave/spacewave/db/sql/sql.pb.js'

const strVal = (s: string): SqlValue => ({
  value: { case: 'strValue', value: s },
})

class FakeResult {
  public readonly id = 1
  constructor(private readonly grid: unknown) {}
  getResultGrid(): Promise<unknown> {
    return Promise.resolve(this.grid)
  }
}

let fakeResult: FakeResult
const navigateToObjects = vi.fn()

function useResourceMock<P, T>(
  parent: { value: P | null },
  factory: (parent: P, signal: AbortSignal) => Promise<T>,
) {
  const [value, setValue] = useState<T | null>(null)
  const [loading, setLoading] = useState(true)
  const parentValue = parent.value
  useEffect(() => {
    let cancelled = false
    if (parentValue == null) return
    void factory(parentValue, new AbortController().signal).then((result) => {
      if (cancelled) return
      setValue(result)
      setLoading(false)
    })
    return () => {
      cancelled = true
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [parentValue])
  return { value, loading, error: null, retry: vi.fn() }
}

vi.mock('@s4wave/web/hooks/useAccessTypedHandle.js', () => ({
  useAccessTypedHandle: () => ({
    value: fakeResult,
    loading: false,
    error: null,
    retry: vi.fn(),
  }),
}))

vi.mock('@aptre/bldr-sdk/hooks/useResource.js', () => ({
  useResource: (parent: never, factory: never) =>
    useResourceMock(parent, factory),
}))

vi.mock('@s4wave/web/object/object.js', () => ({
  getObjectKey: () => 'sql/db/result/1',
}))

vi.mock('@s4wave/web/contexts/space-container-context.js', () => ({
  SpaceContainerContext: {
    useContextSafe: () => ({ navigateToObjects }),
  },
}))

import { SqlQueryResultViewer } from './SqlQueryResultViewer.js'

function renderViewer() {
  return render(
    <SqlQueryResultViewer objectInfo={{}} worldState={{} as never} />,
  )
}

describe('SqlQueryResultViewer', () => {
  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
  })

  it('renders the typed grid and navigates to the source query', async () => {
    fakeResult = new FakeResult({
      columns: [{ name: 'name' }],
      rowBatches: [{ rows: [{ values: [strVal('ada')] }] }],
      rowCount: 1n,
      truncated: false,
      sourceQueryObjectKey: 'sql/db/query/1',
    })
    const user = userEvent.setup()
    renderViewer()

    await waitFor(() => expect(screen.getByText('ada')).toBeTruthy())
    // The bar and the grid toolbar both count the row.
    expect(screen.getAllByText('1 row').length).toBe(2)

    await user.click(screen.getByText('Open query'))
    expect(navigateToObjects).toHaveBeenCalledWith(['sql/db/query/1'])
  })

  it('surfaces an execution error instead of the grid', async () => {
    fakeResult = new FakeResult({
      columns: [],
      rowBatches: [],
      error: { message: 'syntax error near SELCT' },
    })
    renderViewer()
    await waitFor(() =>
      expect(
        screen.getByText("The query didn't finish: syntax error near SELCT"),
      ).toBeTruthy(),
    )
    // Reading the result again returns the same failure, so no Retry button
    // shows.
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull()
  })
})
