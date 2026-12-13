import type { ReactNode } from 'react'
import { LuBox, LuDatabase, LuFileBox } from 'react-icons/lu'

import type { ValueSet } from '@go/github.com/s4wave/spacewave/forge/target/target.pb.js'
import type { Value } from '@go/github.com/s4wave/spacewave/forge/value/value.pb.js'
import { ViewerSectionHeading } from '@s4wave/web/object/ViewerNotice.js'

import { ForgeList, ForgeQuiet, ForgeRow } from './ForgeRow.js'
import { useForgeOpen } from './forge-format.js'

type ForgeValueSetLike = Pick<ValueSet, 'inputs' | 'outputs'>

interface ForgeValueSetDisplayProps {
  title: string
  values?: Value[]
  emptyLabel: string
}

// valueRow words one value: what it points at, where, and its glyph.
function valueRow(value: Value): {
  kind: string
  where: string
  icon: ReactNode
  objectKey?: string
} {
  const snap = value.worldObjectSnapshot
  if (snap?.key) {
    return {
      kind: snap.rev !== undefined ? `rev ${snap.rev}` : 'object',
      where: snap.key,
      icon: <LuBox />,
      objectKey: snap.key,
    }
  }
  if (value.bucketRef?.bucketId) {
    return {
      kind: 'bucket',
      where: value.bucketRef.bucketId,
      icon: <LuDatabase />,
    }
  }
  return { kind: 'block', where: 'Block reference', icon: <LuFileBox /> }
}

// ForgeValueSetDisplay lists a set of named values under a heading: each
// value's name over the object, bucket or block it points at. A value that
// points at a world object opens it.
export function ForgeValueSetDisplay({
  title,
  values,
  emptyLabel,
}: ForgeValueSetDisplayProps) {
  const open = useForgeOpen()
  const rows = values ?? []
  return (
    <section aria-label={title}>
      <ViewerSectionHeading ruled={false} count={rows.length}>
        {title}
      </ViewerSectionHeading>
      {rows.length === 0 ? (
        <ForgeQuiet>{emptyLabel}</ForgeQuiet>
      ) : (
        <ForgeList label={title}>
          {rows.map((value, index) => {
            const row = valueRow(value)
            const name = value.name || `Value ${index + 1}`
            const key = row.objectKey
            return (
              <ForgeRow
                key={`${value.name}:${row.where}`}
                icon={row.icon}
                name={name}
                secondary={row.where}
                meta={row.kind}
                onOpen={key && open ? () => open(key) : undefined}
                openLabel={key ? `Open ${name}` : undefined}
              />
            )
          })}
        </ForgeList>
      )}
    </section>
  )
}

interface ForgeValueSetPanelsProps {
  valueSet?: ForgeValueSetLike
  inputsTitle?: string
  outputsTitle?: string
  emptyInputsLabel?: string
  emptyOutputsLabel?: string
}

// ForgeValueSetPanels lists a value set's inputs, then its outputs.
export function ForgeValueSetPanels({
  valueSet,
  inputsTitle = 'Inputs',
  outputsTitle = 'Outputs',
  emptyInputsLabel = 'No inputs',
  emptyOutputsLabel = 'No outputs',
}: ForgeValueSetPanelsProps) {
  return (
    <div className="flex flex-col gap-2 py-1">
      <ForgeValueSetDisplay
        title={inputsTitle}
        values={valueSet?.inputs}
        emptyLabel={emptyInputsLabel}
      />
      <ForgeValueSetDisplay
        title={outputsTitle}
        values={valueSet?.outputs}
        emptyLabel={emptyOutputsLabel}
      />
    </div>
  )
}
