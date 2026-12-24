import { use, useCallback, useMemo, useState } from 'react'
import {
  LuFileText,
  LuPlay,
  LuPlus,
  LuSave,
  LuTrash2,
  LuUndo2,
} from 'react-icons/lu'

import {
  useResource,
  type Resource,
} from '@aptre/bldr-sdk/hooks/useResource.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { cn } from '@s4wave/web/style/utils.js'
import { Button } from '@s4wave/web/ui/button.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { resourceStatus } from '@s4wave/web/object/viewer-status.js'
import {
  ViewerNotice,
  ViewerSectionHeading,
} from '@s4wave/web/object/ViewerNotice.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'

import type { SqlValue } from '@go/github.com/s4wave/spacewave/db/sql/sql.pb.js'
import { SqlDbTypeID } from '@s4wave/sdk/sql/sql.js'
import { SqlQuery } from '@s4wave/sdk/sql/query/query.js'
import type { GetQueryTextResponse } from '@s4wave/sdk/sql/query/query.pb.js'
import { listObjectsWithType } from '@s4wave/sdk/world/types/types.js'

import {
  buildParam,
  paramKind,
  paramText,
  type SqlParamKind,
} from './sql-cell.js'
import { SqlWorkbenchTargetDbContext } from './sql-workbench-context.js'
import { QueryTypeID } from '@s4wave/sdk/sql/query/query_typeid.pb.js'

interface ParamRow {
  id: number
  kind: SqlParamKind
  text: string
}

// QueryAction is the editor press in flight or the one that last failed.
type QueryAction = 'save' | 'run'

// QueryActionError is a failed save or run and the error's own words.
interface QueryActionError {
  action: QueryAction
  message: string
}

// queryActionErrorText leads a failed save or run with what didn't happen.
function queryActionErrorText(err: QueryActionError): string {
  const lead =
    err.action === 'save' ? "Your changes didn't save" : "The query didn't run"
  return `${lead}: ${err.message}`
}

// PARAM_KIND_LABELS names each parameter type for the type picker.
const PARAM_KIND_LABELS: Record<SqlParamKind, string> = {
  text: 'Text',
  int: 'Whole number',
  float: 'Number',
  blob: 'Bytes (hex)',
  null: 'Empty (NULL)',
}

// PARAM_KINDS orders the parameter types in the type picker.
const PARAM_KINDS: SqlParamKind[] = ['text', 'int', 'float', 'blob', 'null']

// PARAM_PLACEHOLDERS shows the shape each parameter type expects.
const PARAM_PLACEHOLDERS: Record<SqlParamKind, string> = {
  text: '',
  int: 'Like 42',
  float: 'Like 3.5',
  blob: 'Like 0x0a0b',
  null: 'NULL',
}

interface TargetResolution {
  loading: boolean
  targetDbObjectKey: string
  hint: string
}

/**
 * resolveTargetDb picks the database a query runs against: the persisted
 * target, then the workbench target, then the Space's only database.
 */
function resolveTargetDb(
  persistedTarget: string | undefined,
  workbenchTarget: string,
  databaseKeysResource: Resource<string[] | null>,
): TargetResolution {
  if (persistedTarget) {
    return { loading: false, targetDbObjectKey: '', hint: '' }
  }
  if (workbenchTarget) {
    return { loading: false, targetDbObjectKey: workbenchTarget, hint: '' }
  }
  if (databaseKeysResource.error) {
    return {
      loading: false,
      targetDbObjectKey: '',
      hint: `Couldn't look for a database in this Space: ${databaseKeysResource.error.message}`,
    }
  }
  const databaseKeys = databaseKeysResource.value ?? []
  if (databaseKeys.length === 1) {
    return {
      loading: false,
      targetDbObjectKey: databaseKeys[0] ?? '',
      hint: '',
    }
  }
  if (databaseKeysResource.loading && databaseKeysResource.value == null) {
    return { loading: true, targetDbObjectKey: '', hint: '' }
  }
  const hint =
    databaseKeys.length === 0
      ? 'This Space has no SQL database yet. Create one, then enter its key under Database to run this query.'
      : 'This Space has more than one SQL database. Enter the key of the one this query runs against under Database.'
  return { loading: false, targetDbObjectKey: '', hint }
}

// SqlQueryViewer is the full sql/query editor: a SQL text area, typed parameter
// rows, dialect and target-database fields, dirty-tracked save, and a run action
// that executes the persisted query, creates a sql/query-result, and routes to
// it. The run RPC reads its inputs from the persisted query object, so a dirty
// editor saves before running.
export function SqlQueryViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const handle = useAccessTypedHandle(
    worldState,
    objectKey,
    SqlQuery,
    QueryTypeID,
  )

  const workbenchTargetDb = use(SqlWorkbenchTargetDbContext)

  const queryResource = useResource(
    handle,
    async (query, signal) => {
      if (!query) return null
      return query.getQueryText(signal)
    },
    [],
  )

  const loaded = queryResource.value
  const needsSpaceDefaultTarget =
    !!loaded && !loaded.targetDbObjectKey && !workbenchTargetDb
  const databaseKeysResource = useResource(
    worldState,
    async (world, signal) => {
      if (!world) return null
      return listObjectsWithType(world, SqlDbTypeID, signal)
    },
    [],
    { enabled: needsSpaceDefaultTarget },
  )

  const targetResolution = resolveTargetDb(
    loaded?.targetDbObjectKey,
    workbenchTargetDb,
    databaseKeysResource,
  )

  return (
    <div className="bg-background-primary flex h-full w-full flex-col">
      <ViewerBar icon={<LuFileText />} title="SQL Query" />
      <div className="min-h-0 flex-1 overflow-auto">
        <SqlQueryBody
          objectKey={objectKey}
          handle={handle}
          queryResource={queryResource}
          targetResolution={targetResolution}
        />
      </div>
    </div>
  )
}

interface SqlQueryBodyProps {
  objectKey: string
  handle: ReturnType<typeof useAccessTypedHandle<SqlQuery>>
  queryResource: Resource<GetQueryTextResponse | null>
  targetResolution: TargetResolution
}

/** SqlQueryBody shows the query's waiting or failed state, then the editor once the query and its target resolve. */
function SqlQueryBody({
  objectKey,
  handle,
  queryResource,
  targetResolution,
}: SqlQueryBodyProps) {
  const loaded = queryResource.value
  if (!loaded) {
    const status = resourceStatus('the query', queryResource)
    return status ? <ViewerStatus {...status} /> : null
  }
  if (targetResolution.loading) {
    return <ViewerStatus state="waiting" what="the query's database" />
  }
  return (
    <ResolvedSqlQueryEditor
      objectKey={objectKey}
      handle={handle}
      loaded={loaded}
      targetResolution={targetResolution}
    />
  )
}

interface ResolvedSqlQueryEditorProps {
  objectKey: string
  handle: ReturnType<typeof useAccessTypedHandle<SqlQuery>>
  loaded: GetQueryTextResponse
  targetResolution: TargetResolution
}

/** ResolvedSqlQueryEditor mounts the editor for a loaded query and routes opens to the Space container. */
function ResolvedSqlQueryEditor({
  objectKey,
  handle,
  loaded,
  targetResolution,
}: ResolvedSqlQueryEditorProps) {
  const container = SpaceContainerContext.useContextSafe()
  const targetDbObjectKey =
    loaded.targetDbObjectKey || targetResolution.targetDbObjectKey
  return (
    <SqlQueryEditor
      key={`${objectKey}:${targetDbObjectKey}`}
      handle={handle}
      sqlText={loaded.sqlText ?? ''}
      dialectHint={loaded.dialectHint ?? ''}
      targetDbObjectKey={targetDbObjectKey}
      persistedTargetDbObjectKey={loaded.targetDbObjectKey ?? ''}
      targetDbHint={targetResolution.hint}
      parameters={loaded.parameters ?? []}
      onOpenTargetDb={
        container ? (key) => container.navigateToObjects([key]) : undefined
      }
      onResult={
        container
          ? (resultKey) => container.navigateToObjects([resultKey])
          : undefined
      }
    />
  )
}

interface SqlQueryEditorProps {
  handle: ReturnType<typeof useAccessTypedHandle<SqlQuery>>
  sqlText: string
  dialectHint: string
  targetDbObjectKey: string
  persistedTargetDbObjectKey: string
  targetDbHint: string
  parameters: SqlValue[]
  onOpenTargetDb?: (targetDbObjectKey: string) => void
  onResult?: (resultObjectKey: string) => void
}

let nextParamId = 1

function SqlQueryEditor({
  handle,
  sqlText: savedSql,
  dialectHint: savedDialect,
  targetDbObjectKey: savedTargetDb,
  persistedTargetDbObjectKey: persistedTargetDb,
  targetDbHint,
  parameters: savedParameters,
  onOpenTargetDb,
  onResult,
}: SqlQueryEditorProps) {
  // The editor seeds its draft state from the persisted query once. The parent
  // keys this component on the object key, so a different query remounts and
  // reseeds rather than silently overwriting an in-progress edit.
  /* eslint-disable react-doctor/no-derived-useState */
  const [sql, setSql] = useState(savedSql)
  const [dialect, setDialect] = useState(savedDialect)
  const [targetDb, setTargetDb] = useState(savedTargetDb)
  const [params, setParams] = useState<ParamRow[]>(() =>
    paramRowsFromValues(savedParameters),
  )
  /* eslint-enable react-doctor/no-derived-useState */
  const [pending, setPending] = useState<QueryAction | null>(null)
  const [error, setError] = useState<QueryActionError | null>(null)
  const busy = pending !== null

  const textDirty =
    sql !== savedSql ||
    dialect !== savedDialect ||
    targetDb !== persistedTargetDb
  const buildParams = useCallback((): SqlValue[] => {
    return params.map((row) => buildParam(row.kind, row.text))
  }, [params])
  const paramsDirty = useMemo(() => {
    try {
      return !sqlValuesEqual(buildParams(), savedParameters)
    } catch {
      return true
    }
  }, [buildParams, savedParameters])

  // paramError names the first parameter whose draft doesn't parse.
  const paramError = useMemo(() => {
    for (const [index, row] of params.entries()) {
      try {
        buildParam(row.kind, row.text)
      } catch (err) {
        const message = err instanceof Error ? err.message : String(err)
        return `Parameter ${index + 1}: ${message}`
      }
    }
    return null
  }, [params])

  const persist = useCallback(
    async (query: SqlQuery): Promise<void> => {
      if (textDirty) {
        await query.setQueryText(sql, dialect, targetDb)
      }
      if (paramsDirty) {
        await query.setParameters(buildParams())
      }
    },
    [buildParams, dialect, paramsDirty, sql, targetDb, textDirty],
  )

  const handleSave = useCallback(async () => {
    const query = handle.value
    if (!query || paramError) return
    setPending('save')
    setError(null)
    try {
      await persist(query)
    } catch (err) {
      setError({
        action: 'save',
        message: err instanceof Error ? err.message : String(err),
      })
    } finally {
      setPending(null)
    }
  }, [handle.value, paramError, persist])

  const handleRun = useCallback(async () => {
    const query = handle.value
    if (!query || paramError || !targetDb.trim()) return
    setPending('run')
    setError(null)
    try {
      await persist(query)
    } catch (err) {
      setError({
        action: 'save',
        message: err instanceof Error ? err.message : String(err),
      })
      setPending(null)
      return
    }
    try {
      const resp = await query.run(0)
      if (resp.error) {
        setError({ action: 'run', message: resp.error })
      }
      if (resp.resultObjectKey) {
        onResult?.(resp.resultObjectKey)
      }
    } catch (err) {
      setError({
        action: 'run',
        message: err instanceof Error ? err.message : String(err),
      })
    } finally {
      setPending(null)
    }
  }, [handle.value, onResult, paramError, persist, targetDb])

  const handleDiscard = useCallback(() => {
    setSql(savedSql)
    setDialect(savedDialect)
    setTargetDb(savedTargetDb)
    setParams(paramRowsFromValues(savedParameters))
    setError(null)
  }, [savedDialect, savedParameters, savedSql, savedTargetDb])

  const addParam = useCallback(() => {
    const id = nextParamId++
    setParams((rows) => [...rows, { id, kind: 'text', text: '' }])
  }, [])

  const updateParam = useCallback((id: number, patch: Partial<ParamRow>) => {
    setParams((rows) =>
      rows.map((row) => (row.id === id ? { ...row, ...patch } : row)),
    )
  }, [])

  const removeParam = useCallback((id: number) => {
    setParams((rows) => rows.filter((row) => row.id !== id))
  }, [])

  const canRun =
    !busy && paramError == null && !!sql.trim() && !!targetDb.trim()

  return (
    <>
      <QueryNotices
        error={error}
        paramError={paramError}
        targetHint={targetDb.trim() ? '' : targetDbHint}
      />
      <div className="viewer-inset">
        <div className="mx-auto flex max-w-4xl min-w-0 flex-col gap-4">
          <QueryToolbar
            pending={pending}
            canRun={canRun}
            canSave={!busy && paramError == null && (textDirty || paramsDirty)}
            canDiscard={!busy && (textDirty || paramsDirty)}
            onRun={() => void handleRun()}
            onSave={() => void handleSave()}
            onDiscard={handleDiscard}
          />

          <label className="flex flex-col gap-1">
            <span className="text-foreground-alt/70 text-xs font-medium">
              Query
            </span>
            <textarea
              aria-label="Query text"
              value={sql}
              onChange={(e) => setSql(e.target.value)}
              disabled={busy}
              spellCheck={false}
              rows={10}
              className={cn(
                'border-foreground/10 bg-background-primary text-foreground w-full min-w-0 rounded-md border px-3 py-2 font-mono text-xs',
                'focus-visible:ring-ring focus-visible:ring-1 focus-visible:outline-none',
              )}
            />
          </label>

          <QueryTargetFields
            dialect={dialect}
            targetDb={targetDb}
            busy={busy}
            onDialectChange={setDialect}
            onTargetDbChange={setTargetDb}
            onOpenTargetDb={onOpenTargetDb}
          />

          <ParametersPanel
            params={params}
            busy={busy}
            onAdd={addParam}
            onChange={updateParam}
            onRemove={removeParam}
          />
        </div>
      </div>
    </>
  )
}

interface QueryNoticesProps {
  error: QueryActionError | null
  paramError: string | null
  targetHint: string
}

/**
 * QueryNotices draws the editor's notices under the bar: a failed save or run,
 * a parameter it can't read, and a missing database.
 */
function QueryNotices({ error, paramError, targetHint }: QueryNoticesProps) {
  return (
    <>
      {error ? (
        <ViewerNotice testId="sql-query-error" role="alert" tone="alert">
          {queryActionErrorText(error)}
        </ViewerNotice>
      ) : null}
      {paramError ? (
        <ViewerNotice
          testId="sql-query-param-error"
          role="alert"
          tone="warning"
        >
          {paramError}
        </ViewerNotice>
      ) : null}
      {targetHint ? (
        <ViewerNotice
          testId="sql-query-target-hint"
          role="status"
          tone="warning"
        >
          {targetHint}
        </ViewerNotice>
      ) : null}
    </>
  )
}

interface QueryToolbarProps {
  pending: QueryAction | null
  canRun: boolean
  canSave: boolean
  canDiscard: boolean
  onRun: () => void
  onSave: () => void
  onDiscard: () => void
}

/**
 * QueryToolbar renders the run, save and discard actions of the query editor,
 * naming the press at work while it works. The presses wrap in a narrow pane.
 */
function QueryToolbar({
  pending,
  canRun,
  canSave,
  canDiscard,
  onRun,
  onSave,
  onDiscard,
}: QueryToolbarProps) {
  return (
    <div className="flex flex-wrap items-center gap-2">
      <Button
        variant="default"
        onClick={onRun}
        disabled={!canRun}
        size="toolbar"
      >
        <LuPlay className="size-3.5" />
        {pending === 'run' ? 'Running…' : 'Run'}
      </Button>
      <Button
        variant="outline"
        onClick={onSave}
        disabled={!canSave}
        size="toolbar"
      >
        <LuSave className="size-3.5" />
        {pending === 'save' ? 'Saving…' : 'Save'}
      </Button>
      <Button
        variant="ghost"
        onClick={onDiscard}
        disabled={!canDiscard}
        size="toolbar"
      >
        <LuUndo2 className="size-3.5" />
        Discard
      </Button>
    </div>
  )
}

interface QueryTargetFieldsProps {
  dialect: string
  targetDb: string
  busy: boolean
  onDialectChange: (dialect: string) => void
  onTargetDbChange: (targetDb: string) => void
  onOpenTargetDb?: (targetDbObjectKey: string) => void
}

/**
 * QueryTargetFields edits the dialect hint and the key of the database the
 * query runs against. The fields stack in a narrow pane.
 */
function QueryTargetFields({
  dialect,
  targetDb,
  busy,
  onDialectChange,
  onTargetDbChange,
  onOpenTargetDb,
}: QueryTargetFieldsProps) {
  return (
    <div className="grid gap-4 md:grid-cols-2">
      <label className="flex flex-col gap-1">
        <span className="text-foreground-alt/70 text-xs font-medium">
          Dialect
        </span>
        <input
          aria-label="Dialect"
          placeholder="Like mysql"
          value={dialect}
          onChange={(e) => onDialectChange(e.target.value)}
          disabled={busy}
          spellCheck={false}
          className="border-foreground/10 bg-background-primary text-foreground focus-visible:ring-ring w-full min-w-0 rounded-md border px-3 py-1.5 font-mono text-xs focus-visible:ring-1 focus-visible:outline-none"
        />
      </label>
      <div className="flex flex-col gap-1">
        <span className="text-foreground-alt/70 text-xs font-medium">
          Database
        </span>
        <div className="flex min-w-0 items-center gap-2">
          <input
            aria-label="Database key"
            value={targetDb}
            onChange={(e) => onTargetDbChange(e.target.value)}
            disabled={busy}
            spellCheck={false}
            className="border-foreground/10 bg-background-primary text-foreground focus-visible:ring-ring min-w-0 flex-1 rounded-md border px-3 py-1.5 font-mono text-xs focus-visible:ring-1 focus-visible:outline-none"
          />
          {onOpenTargetDb && targetDb.trim() ? (
            <Button
              variant="ghost"
              onClick={() => onOpenTargetDb(targetDb)}
              className="shrink-0"
              size="toolbarText"
            >
              Open database
            </Button>
          ) : null}
        </div>
      </div>
    </div>
  )
}

interface ParametersPanelProps {
  params: ParamRow[]
  busy: boolean
  onAdd: () => void
  onChange: (id: number, patch: Partial<ParamRow>) => void
  onRemove: (id: number) => void
}

/**
 * ParametersPanel lists the values the query's ? placeholders take, in order,
 * and adds new ones.
 */
function ParametersPanel({
  params,
  busy,
  onAdd,
  onChange,
  onRemove,
}: ParametersPanelProps) {
  return (
    <section className="border-foreground/8 min-w-0 rounded-lg border">
      <div className="border-foreground/8 flex items-center justify-between gap-2 border-b pr-1.5">
        <ViewerSectionHeading inset="table" ruled={false} count={params.length}>
          Parameters
        </ViewerSectionHeading>
        <Button variant="ghost" onClick={onAdd} disabled={busy} size="xs">
          <LuPlus className="size-3" />
          Add parameter
        </Button>
      </div>
      {params.length === 0 ? (
        <div className="text-foreground-alt/60 px-3.5 py-3 text-xs">
          No parameters. Write ? in the query for each value it takes, then
          press Add parameter for each one, in order.
        </div>
      ) : (
        <div className="divide-foreground/8 divide-y">
          {params.map((row, index) => (
            <ParamEditorRow
              key={row.id}
              index={index}
              row={row}
              disabled={busy}
              onChange={onChange}
              onRemove={onRemove}
            />
          ))}
        </div>
      )}
    </section>
  )
}

function paramRowsFromValues(values: SqlValue[]): ParamRow[] {
  const rows: ParamRow[] = []
  for (const value of values) {
    rows.push({
      id: nextParamId++,
      kind: paramKind(value),
      text: paramText(value),
    })
  }
  return rows
}

function sqlValuesEqual(left: SqlValue[], right: SqlValue[]): boolean {
  if (left.length !== right.length) return false
  for (let i = 0; i < left.length; i++) {
    if (!sqlValueEqual(left[i], right[i])) return false
  }
  return true
}

function sqlValueEqual(
  left: SqlValue | undefined,
  right: SqlValue | undefined,
): boolean {
  const leftValue = left?.value
  const rightValue = right?.value
  if (leftValue?.case !== rightValue?.case) return false
  switch (leftValue?.case) {
    case undefined:
      return true
    case 'intValue':
      return (
        rightValue?.case === 'intValue' && leftValue.value === rightValue.value
      )
    case 'floatValue':
      return (
        rightValue?.case === 'floatValue' &&
        leftValue.value === rightValue.value
      )
    case 'strValue':
      return (
        rightValue?.case === 'strValue' && leftValue.value === rightValue.value
      )
    case 'blobValue':
      return (
        rightValue?.case === 'blobValue' &&
        bytesEqual(leftValue.value, rightValue.value)
      )
  }
}

function bytesEqual(left: Uint8Array, right: Uint8Array | undefined): boolean {
  if (!right || left.length !== right.length) return false
  for (let i = 0; i < left.length; i++) {
    if (left[i] !== right[i]) return false
  }
  return true
}

function paramKindFromInput(value: string): SqlParamKind {
  switch (value) {
    case 'text':
    case 'int':
    case 'float':
    case 'blob':
    case 'null':
      return value
    default:
      return 'text'
  }
}

interface ParamEditorRowProps {
  index: number
  row: ParamRow
  disabled: boolean
  onChange: (id: number, patch: Partial<ParamRow>) => void
  onRemove: (id: number) => void
}

function ParamEditorRow({
  index,
  row,
  disabled,
  onChange,
  onRemove,
}: ParamEditorRowProps) {
  return (
    <div className="flex min-w-0 items-center gap-2 px-3 py-1.5">
      <span className="text-foreground-alt/60 w-6 shrink-0 text-right text-xs tabular-nums">
        {index + 1}
      </span>
      <select
        aria-label={`Parameter ${index + 1} type`}
        value={row.kind}
        onChange={(e) =>
          onChange(row.id, { kind: paramKindFromInput(e.target.value) })
        }
        disabled={disabled}
        className="border-foreground/10 bg-background-primary text-foreground w-28 shrink-0 rounded border px-1.5 py-1 text-xs"
      >
        {PARAM_KINDS.map((kind) => (
          <option key={kind} value={kind}>
            {PARAM_KIND_LABELS[kind]}
          </option>
        ))}
      </select>
      <input
        aria-label={`Parameter ${index + 1} value`}
        value={row.text}
        onChange={(e) => onChange(row.id, { text: e.target.value })}
        disabled={disabled || row.kind === 'null'}
        spellCheck={false}
        placeholder={PARAM_PLACEHOLDERS[row.kind]}
        className="border-foreground/10 bg-background-primary text-foreground focus-visible:ring-ring min-w-0 flex-1 rounded border px-2 py-1 font-mono text-xs focus-visible:ring-1 focus-visible:outline-none disabled:opacity-50"
      />
      <Button
        aria-label={`Remove parameter ${index + 1}`}
        title={`Remove parameter ${index + 1}`}
        onClick={() => onRemove(row.id)}
        disabled={disabled}
        variant="dangerGhost"
        size="iconXs"
        className="shrink-0"
      >
        <LuTrash2 className="size-3.5" />
      </Button>
    </div>
  )
}
