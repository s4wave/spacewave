import type { ReactNode } from 'react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'

/**
 * ViewerStatusProps is what a viewer shows before, instead of or above its
 * object:
 *
 * - waiting: nothing has arrived yet. what names the record, such as "the
 *   notebook". rows is how many skeleton rows fill the body under that line.
 *   With rows 0 the line alone is drawn, one row tall, for a viewer that
 *   draws its stage under it.
 * - failed: the read failed. message says what went wrong. retry is set only
 *   when reading again can succeed, and the notice offers it. The notice is
 *   one row, so a viewer whose record arrived earlier draws it above the
 *   record rather than in its place.
 * - empty: the record arrived and holds nothing to show. message says so and,
 *   where one exists, names the press that fills it.
 *
 * ViewerStatus.tla checks that each press shows where it can succeed and that
 * a record that arrived stays drawn through a re-read, and through a failure
 * in a viewer that draws resourceContent.
 */
export type ViewerStatusProps =
  | { state: 'waiting'; what: string; rows?: number }
  | {
      state: 'failed'
      message: string
      retry?: () => void
      retryLabel?: string
    }
  | { state: 'empty'; message: ReactNode; icon?: ReactNode }

/**
 * resourceStatus returns the status of the resources a viewer reads: failed
 * with the failed resource's retry, waiting while one is read with nothing
 * arrived yet, or null. A resource read again keeps its value while the read
 * runs, so it does not wait. A failed resource holds no value, only the last
 * value it had. A viewer opts in to keeping its record through a failure by
 * drawing resourceContent: then the viewer draws the resource failure as a
 * notice above that stale record, never an empty claim from it, and the
 * notice's Retry reads again behind it. A viewer that draws only the value lets
 * the failure take the body. what names the record, such as "the notebook".
 */
export function resourceStatus(
  what: string,
  ...resources: Resource<unknown>[]
): ViewerStatusProps | null {
  const failed = resources.find((r) => r.error)
  if (failed?.error) {
    return {
      state: 'failed',
      message: `Could not read ${what}: ${failed.error.message}`,
      retry: failed.retry,
    }
  }
  if (resources.some((r) => r.loading && r.value == null)) {
    return { state: 'waiting', what }
  }
  return null
}
