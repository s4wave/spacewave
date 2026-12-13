import type { ReactNode } from 'react'

import { resourceContent } from '@aptre/bldr-sdk/hooks/index.js'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import { LuCircleAlert } from 'react-icons/lu'

import type { EntityRow, KeyedSet } from '@s4wave/sdk/world/entity-set.js'
import {
  entitySetFailures,
  entitySetRows,
} from '@s4wave/web/hooks/useEntitySet.js'
import { ViewerStatus } from '@s4wave/web/object/ViewerStatus.js'
import { resourceStatus } from '@s4wave/web/object/viewer-status.js'
import { LoadingInline } from '@s4wave/web/ui/loading/LoadingInline.js'

import { ForgeList, ForgeQuiet, ForgeRow } from './ForgeRow.js'
import { shortKey } from './forge-format.js'

// ForgeSetRow is one member of a set with its decoded body.
export interface ForgeSetRow<T> {
  objectKey: string
  value: T
}

interface ForgeSetListProps<T> {
  set: Resource<KeyedSet<EntityRow<T>>>
  // what labels the set in a failure, such as "the tasks".
  what: string
  icon: ReactNode
  loadingLabel: string
  emptyLabel: string
  // renderRow draws one row. It should return a memoized row keyed by
  // objectKey, so a change to one member draws only that row.
  renderRow: (row: ForgeSetRow<T>) => ReactNode
  // compare orders the rows. Without it, they keep the listing order.
  compare?: (a: ForgeSetRow<T>, b: ForgeSetRow<T>) => number
}

// ForgeSetList draws a followed set of Forge objects as a ForgeList. Before
// the first page it shows the loading line, or the failure with Retry. Once
// rows arrived it keeps them through every later read and failure: a failure
// draws a notice with Retry above them, and while later pages of the first read load, a
// line under them says how many are still loading. A member whose body
// could not be decoded draws a row that says so, after the others.
export function ForgeSetList<T>({
  set,
  what,
  icon,
  loadingLabel,
  emptyLabel,
  renderRow,
  compare,
}: ForgeSetListProps<T>) {
  const value = resourceContent(set)
  const status = resourceStatus(what, set)
  const listed = entitySetRows(value)
  const rows = compare ? listed.toSorted(compare) : listed
  const undecoded = entitySetFailures(value)
  const failed = status?.state === 'failed' ? status : null

  if (
    !value ||
    (rows.length === 0 && undecoded.length === 0 && !value.complete)
  ) {
    if (failed) return <ViewerStatus {...failed} />
    return (
      <ForgeQuiet>
        <LoadingInline label={loadingLabel} size="sm" tone="subtle" />
      </ForgeQuiet>
    )
  }

  const loadingMore = value.complete
    ? 0
    : value.keys.length - rows.length - undecoded.length
  return (
    <>
      {failed && <ViewerStatus {...failed} />}
      {rows.length === 0 && undecoded.length === 0 ? (
        <ForgeQuiet icon={icon}>{emptyLabel}</ForgeQuiet>
      ) : (
        <ForgeList label={listName(what)}>
          {rows.map(renderRow)}
          {undecoded.map(({ objectKey, error }) => (
            <ForgeRow
              key={objectKey}
              icon={<LuCircleAlert className="text-destructive" />}
              name={`Could not read ${shortKey(objectKey)}`}
              secondary={error}
              alert
            />
          ))}
        </ForgeList>
      )}
      {loadingMore > 0 && (
        <ForgeQuiet>
          <LoadingInline
            label={`Loading ${loadingMore} more`}
            size="sm"
            tone="subtle"
          />
        </ForgeQuiet>
      )}
    </>
  )
}

// listName names a list from its what phrase: "the passes" is "Passes".
function listName(what: string): string {
  const name = what.replace(/^the /, '')
  return name.charAt(0).toUpperCase() + name.slice(1)
}
