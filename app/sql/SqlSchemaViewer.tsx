import { useCallback, useState } from 'react'
import { LuTable } from 'react-icons/lu'

import { useResource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { SpaceContainerContext } from '@s4wave/web/contexts/space-container-context.js'
import { useAccessTypedHandle } from '@s4wave/web/hooks/useAccessTypedHandle.js'
import type { ObjectViewerComponentProps } from '@s4wave/web/object/object.js'
import { getObjectKey } from '@s4wave/web/object/object.js'
import { useObjectName } from '@s4wave/web/object/object-viewer-context.js'
import {
  ViewerStatus,
  type ViewerStatusProps,
} from '@s4wave/web/object/ViewerStatus.js'
import { resourceStatus } from '@s4wave/web/object/viewer-status.js'
import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { ViewerBar } from '@s4wave/web/object/ViewerBar.js'
import { createWorldObject } from '@s4wave/sdk/world/utils.js'
import { setObjectType } from '@s4wave/sdk/world/types/types.js'

import { SqlDatabase } from '@s4wave/sdk/sql/sql.js'
import { SqlSchema } from '@s4wave/sdk/sql/schema/schema.js'
import { TableView } from '@s4wave/sdk/sql/table-view/table-view.pb.js'
import { SchemaTypeID } from '@s4wave/sdk/sql/schema/schema_typeid.pb.js'
import { TableViewTypeID } from '@s4wave/sdk/sql/table-view/table-view_typeid.pb.js'

// SqlSchemaViewer is the full sql/schema viewer: a table list with live row
// counts queried from the target database, and an action that opens a table as
// a sql/table-view child object.
export function SqlSchemaViewer({
  objectInfo,
  worldState,
}: ObjectViewerComponentProps) {
  const objectKey = getObjectKey(objectInfo)
  const container = SpaceContainerContext.useContextSafe()
  const handle = useAccessTypedHandle(
    worldState,
    objectKey,
    SqlSchema,
    SchemaTypeID,
  )

  const schemaResource = useResource(
    handle,
    async (schema, signal) => {
      if (!schema) return null
      const [metadata, tables] = await Promise.all([
        schema.getSchema(signal),
        schema.listTables(signal),
      ])
      return { metadata: metadata.schema, tables: tables.tables ?? [] }
    },
    [],
  )

  // The row-count query targets the schema's owning database object. The handle
  // resolves to null until the schema metadata specifies a target db.
  const targetDbKey = schemaResource.value?.metadata?.targetDbObjectKey ?? ''
  const dbHandle = useAccessTypedHandle(worldState, targetDbKey, SqlDatabase)
  useObjectName(schemaResource.value?.metadata?.displayName)

  const [openError, setOpenError] = useState<string | null>(null)

  // handleOpenTable creates a sql/table-view child bound to this schema and
  // table, then routes to it.
  const handleOpenTable = useCallback(
    async (tableName: string) => {
      if (!container) return
      setOpenError(null)
      try {
        const spaceWorld = container.spaceWorld
        const viewKey = `${objectKey}/table/${tableName}/${Date.now().toString(36)}`
        using stage = await spaceWorld.stageWorldState()
        using cursor = await stage.buildStorageCursor()
        const created = await createWorldObject(
          spaceWorld,
          cursor,
          viewKey,
          (objectCursor) =>
            objectCursor.setBlock({
              data: TableView.toBinary({
                targetSchemaObjectKey: objectKey,
                targetTableName: tableName,
              }),
              markDirty: true,
            }),
        )
        try {
          await setObjectType(spaceWorld, viewKey, TableViewTypeID)
        } finally {
          created.objectState.release()
        }
        container.navigateToObjects([viewKey])
      } catch (err) {
        setOpenError(err instanceof Error ? err.message : String(err))
      }
    },
    [container, objectKey],
  )

  const schema = schemaResource.value
  const read = resourceStatus('the schema', schemaResource)
  let status: ViewerStatusProps | null = null
  if (read && (read.state === 'failed' || schema == null)) status = read
  else if (schema && schema.tables.length === 0) {
    status = {
      state: 'empty',
      icon: <LuTable />,
      message:
        'This schema has no tables yet. Open its database, press Query Editor and run CREATE TABLE to add one.',
    }
  }
  const schemaName = schema?.metadata?.schemaName ?? ''

  return (
    <div className="bg-background-primary flex h-full w-full flex-col">
      <ViewerBar
        icon={<LuTable />}
        title="SQL Schema"
        description={schemaLine(schemaName, schema?.tables.length)}
      />

      {openError ? (
        <ViewerNotice testId="sql-schema-open-error" role="alert" tone="alert">
          {`The table didn't open: ${openError}`}
        </ViewerNotice>
      ) : null}

      {status ? (
        <div className="min-h-0 flex-1">
          <ViewerStatus {...status} />
        </div>
      ) : (
        <div className="viewer-inset min-h-0 flex-1 overflow-auto">
          {schema && schema.tables.length > 0 ? (
            <div className="border-foreground/8 divide-foreground/8 divide-y rounded-lg border">
              {schema.tables.map((table) => (
                <TableRow
                  key={table.name ?? ''}
                  tableName={table.name ?? ''}
                  schemaName={schemaName}
                  dbHandle={dbHandle}
                  canOpen={container != null}
                  onOpen={handleOpenTable}
                />
              ))}
            </div>
          ) : null}
        </div>
      )}
    </div>
  )
}

interface TableRowProps {
  tableName: string
  schemaName: string
  dbHandle: ReturnType<typeof useAccessTypedHandle<SqlDatabase>>
  canOpen: boolean
  onOpen: (tableName: string) => Promise<void>
}

// TableRow renders one table with a row count queried from the target database
// and an open action that materializes a sql/table-view.
function TableRow({
  tableName,
  schemaName,
  dbHandle,
  canOpen,
  onOpen,
}: TableRowProps) {
  const countResource = useResource(
    dbHandle,
    async (db, signal) => {
      if (!db || !tableName) return null
      const qualified = schemaName
        ? `${quote(schemaName)}.${quote(tableName)}`
        : quote(tableName)
      const result = await db.query(
        `SELECT COUNT(*) FROM ${qualified}`,
        [],
        signal,
      )
      const cell = result.rows[0]?.values?.[0]?.value
      if (cell?.case === 'intValue') return cell.value
      return null
    },
    [tableName, schemaName],
  )

  const handleOpen = useCallback(
    () => void onOpen(tableName),
    [onOpen, tableName],
  )

  const count = countResource.value

  return (
    <button
      type="button"
      onClick={handleOpen}
      disabled={!canOpen}
      title={canOpen ? `Open ${tableName || 'this table'}` : undefined}
      className="hover:bg-foreground/5 flex w-full min-w-0 items-center gap-2 px-3 py-2 text-left transition-colors disabled:cursor-default"
    >
      <LuTable className="text-foreground-alt/60 size-3.5 shrink-0" />
      <span className="text-foreground min-w-0 flex-1 truncate font-mono text-xs">
        {tableName || 'Unnamed table'}
      </span>
      {countResource.loading && count == null ? (
        <span
          aria-label="Counting rows"
          className="text-foreground-alt/40 micro-text shrink-0"
        >
          …
        </span>
      ) : count != null ? (
        <span className="text-foreground-alt/50 shrink-0 text-xs whitespace-nowrap tabular-nums">
          {count === 1n ? '1 row' : `${count.toString()} rows`}
        </span>
      ) : null}
    </button>
  )
}

function quote(identifier: string): string {
  return `\`${identifier.replaceAll('`', '``')}\``
}

// schemaLine is the bar's muted line: the schema's name and its table count.
function schemaLine(name: string | undefined, tables: number | undefined) {
  const parts = [name]
  if (tables !== undefined)
    parts.push(`${tables} ${tables === 1 ? 'table' : 'tables'}`)
  return parts.filter(Boolean).join(', ') || undefined
}
