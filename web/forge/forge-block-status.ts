import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { ViewerStatusProps } from '@s4wave/web/object/ViewerStatus.js'
import { resourceStatus } from '@s4wave/web/object/viewer-status.js'

// forgeBlockStatus is what a Forge viewer shows in place of its tabs while
// its entity block is read: waiting, failed with Retry, or empty when the
// object holds no block. Null once the block has arrived.
export function forgeBlockStatus(
  what: string,
  block: Resource<unknown>,
): ViewerStatusProps | null {
  const status = resourceStatus(what, block)
  if (status || block.value != null) return status
  return { state: 'empty', message: `No data is stored for ${what} yet.` }
}
