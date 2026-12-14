import { useEffect, useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import type { SqlValue } from '@go/github.com/s4wave/spacewave/db/sql/sql.pb.js'

import { SqlWorkbenchTargetDbContext } from './sql-workbench-context.js'

// FakeQuery drives the viewer through the SqlQuery handle surface.
class FakeQuery {
  public readonly id = 1
  public savedText?: { sql: string; dialect: string; targetDb: string }
  public savedParams?: SqlValue[]
  public runMaxRows?: number
  public runResult = { resultObjectKey: 'sql/db/result/abc', error: '' }

  constructor(
    public sqlText: string,
    public dialectHint: string,
    public targetDbObjectKey: string,
    public parameters: SqlValue[] = [],
  ) {}

  getQueryText(): Promise<{
    sqlText: string
    dialectHint: string
    targetDbObjectKey: string
    parameters: SqlValue[]
  }> {
    return Promise.resolve({
      sqlText: this.sqlText,
      dialectHint: this.dialectHint,
      targetDbObjectKey: this.targetDbObjectKey,
      parameters: this.parameters,
    })
  }

  setQueryText(
    sqlText: string,
    dialectHint: string,
    targetDb: string,
  ): Promise<void> {
    this.savedText = { sql: sqlText, dialect: dialectHint, targetDb }
    return Promise.resolve()
  }

  setParameters(parameters: SqlValue[]): Promise<void> {
    this.savedParams = parameters
    return Promise.resolve()
  }

  run(maxRows: number): Promise<{ error: string; resultObjectKey: string }> {
    this.runMaxRows = maxRows
    return Promise.resolve(this.runResult)
  }
}

let fakeQuery: FakeQuery
const navigateToObjects = vi.fn()

interface RenderOptions {
  workbenchTargetDbObjectKey?: string
  databaseKeys?: string[]
}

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
    value: fakeQuery,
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
  getObjectKey: () => 'sql/db/query/1',
}))

vi.mock('@s4wave/web/contexts/space-container-context.js', () => ({
  SpaceContainerContext: {
    useContextSafe: () => ({ navigateToObjects }),
  },
}))

import { SqlQueryViewer } from './SqlQueryViewer.js'

function renderViewer({
  workbenchTargetDbObjectKey = '',
  databaseKeys,
}: RenderOptions = {}) {
  const worldState =
    databaseKeys == null
      ? {}
      : {
          value: {
            listObjectsWithType: vi.fn(() => Promise.resolve(databaseKeys)),
          },
        }
  const viewer = (
    <SqlQueryViewer objectInfo={{}} worldState={worldState as never} />
  )
  return render(
    workbenchTargetDbObjectKey ? (
      <SqlWorkbenchTargetDbContext.Provider value={workbenchTargetDbObjectKey}>
        {viewer}
      </SqlWorkbenchTargetDbContext.Provider>
    ) : (
      viewer
    ),
  )
}

describe('SqlQueryViewer', () => {
  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
  })

  it('loads persisted query text into the editor', async () => {
    fakeQuery = new FakeQuery('SELECT 1', 'mysql', 'sql/db')
    renderViewer()
    await waitFor(() =>
      expect(
        screen.getByLabelText<HTMLTextAreaElement>('Query text').value,
      ).toBe('SELECT 1'),
    )
    expect(screen.getByLabelText<HTMLInputElement>('Dialect').value).toBe(
      'mysql',
    )
  })

  it('hydrates persisted parameters without marking them dirty until edited', async () => {
    fakeQuery = new FakeQuery(
      'SELECT name FROM people WHERE id = ?',
      'mysql',
      'sql/db',
      [
        { value: { case: 'intValue', value: 7n } },
        { value: { case: 'blobValue', value: new Uint8Array([10, 11]) } },
      ],
    )
    const user = userEvent.setup()
    renderViewer()

    await waitFor(() =>
      expect(
        screen.getByLabelText<HTMLInputElement>('Parameter 1 value').value,
      ).toBe('7'),
    )
    expect(
      screen.getByLabelText<HTMLSelectElement>('Parameter 1 type').value,
    ).toBe('int')
    expect(
      screen.getByLabelText<HTMLSelectElement>('Parameter 2 type').value,
    ).toBe('blob')
    expect(
      screen.getByLabelText<HTMLInputElement>('Parameter 2 value').value,
    ).toBe('0x0a0b')
    expect(screen.getByText<HTMLButtonElement>('Save').disabled).toBe(true)
    expect(fakeQuery.savedParams).toBeUndefined()

    await user.clear(
      screen.getByLabelText<HTMLInputElement>('Parameter 1 value'),
    )
    await user.type(
      screen.getByLabelText<HTMLInputElement>('Parameter 1 value'),
      '8',
    )

    expect(screen.getByText<HTMLButtonElement>('Save').disabled).toBe(false)
    await user.click(screen.getByText<HTMLButtonElement>('Save'))

    await waitFor(() =>
      expect(fakeQuery.savedParams).toEqual([
        { value: { case: 'intValue', value: 8n } },
        { value: { case: 'blobValue', value: new Uint8Array([10, 11]) } },
      ]),
    )
    expect(fakeQuery.savedText).toBeUndefined()
  })

  it('persists edited text and runs, routing to the result', async () => {
    fakeQuery = new FakeQuery('SELECT 1', 'mysql', 'sql/db')
    const user = userEvent.setup()
    renderViewer()

    await waitFor(() =>
      expect(
        screen.getByLabelText<HTMLTextAreaElement>('Query text'),
      ).toBeTruthy(),
    )
    const textarea = screen.getByLabelText<HTMLTextAreaElement>('Query text')
    await user.clear(textarea)
    await user.type(textarea, 'SELECT 2')

    await user.click(screen.getByText<HTMLButtonElement>('Run'))

    await waitFor(() => expect(fakeQuery.runMaxRows).toBe(0))
    expect(fakeQuery.savedText?.sql).toBe('SELECT 2')
    expect(navigateToObjects).toHaveBeenCalledWith(['sql/db/result/abc'])
  })

  it('defaults an embedded workbench query to the workbench database', async () => {
    fakeQuery = new FakeQuery('SELECT 1', 'mysql', '')
    const user = userEvent.setup()
    renderViewer({ workbenchTargetDbObjectKey: 'sql/db' })

    await waitFor(() =>
      expect(
        screen.getByLabelText<HTMLInputElement>('Database key').value,
      ).toBe('sql/db'),
    )
    await user.click(screen.getByText<HTMLButtonElement>('Run'))

    await waitFor(() => expect(fakeQuery.runMaxRows).toBe(0))
    expect(fakeQuery.savedText?.targetDb).toBe('sql/db')
    expect(navigateToObjects).toHaveBeenCalledWith(['sql/db/result/abc'])
  })

  it('defaults a standalone query to the sole database in the Space', async () => {
    fakeQuery = new FakeQuery('SELECT 1', 'mysql', '')
    const user = userEvent.setup()
    renderViewer({ databaseKeys: ['sql/db'] })

    await waitFor(() =>
      expect(
        screen.getByLabelText<HTMLInputElement>('Database key').value,
      ).toBe('sql/db'),
    )
    await user.click(screen.getByText<HTMLButtonElement>('Run'))

    await waitFor(() => expect(fakeQuery.runMaxRows).toBe(0))
    expect(fakeQuery.savedText?.targetDb).toBe('sql/db')
  })

  it('disables run with a target hint when the default database is ambiguous', async () => {
    fakeQuery = new FakeQuery('SELECT 1', 'mysql', '')
    renderViewer({ databaseKeys: ['sql/db-a', 'sql/db-b'] })

    await waitFor(() =>
      expect(
        screen.getByText(/This Space has more than one SQL database/),
      ).toBeTruthy(),
    )
    expect(screen.getByTestId('sql-query-target-hint')).toBeTruthy()
    expect(screen.getByText<HTMLButtonElement>('Run').disabled).toBe(true)
  })

  it('blocks run on a malformed integer parameter', async () => {
    fakeQuery = new FakeQuery('SELECT ?', 'mysql', 'sql/db')
    const user = userEvent.setup()
    renderViewer()

    await waitFor(() => expect(screen.getByText('Add parameter')).toBeTruthy())
    await user.click(screen.getByText('Add parameter'))
    await user.selectOptions(
      screen.getByLabelText<HTMLSelectElement>('Parameter 1 type'),
      'int',
    )
    await user.type(
      screen.getByLabelText<HTMLInputElement>('Parameter 1 value'),
      'abc',
    )

    expect(screen.getByText<HTMLButtonElement>('Run').disabled).toBe(true)
    expect(screen.getByTestId('sql-query-param-error').textContent).toBe(
      'Parameter 1: "abc" isn\'t a whole number.',
    )
  })

  it('names a failed run apart from a failed save', async () => {
    fakeQuery = new FakeQuery('SELCT 1', 'mysql', 'sql/db')
    fakeQuery.runResult = {
      resultObjectKey: '',
      error: 'syntax error near SELCT',
    }
    const user = userEvent.setup()
    renderViewer()

    await waitFor(() => expect(screen.getByText('Run')).toBeTruthy())
    await user.click(screen.getByText<HTMLButtonElement>('Run'))

    await waitFor(() =>
      expect(screen.getByTestId('sql-query-error').textContent).toBe(
        "The query didn't run: syntax error near SELCT",
      ),
    )
    expect(screen.getByRole('alert').textContent).toContain('SELCT')
    expect(navigateToObjects).not.toHaveBeenCalled()
  })

  it('explains an empty parameter list in plain words', async () => {
    fakeQuery = new FakeQuery('SELECT 1', 'mysql', 'sql/db')
    renderViewer()

    await waitFor(() =>
      expect(
        screen.getByText(/No parameters\. Write \? in the query/),
      ).toBeTruthy(),
    )
    expect(screen.getByRole('heading', { name: /Parameters/ })).toBeTruthy()
  })
})
