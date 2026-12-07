import { useMemo } from 'react'

import { useResource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { Root } from '@s4wave/sdk/root/root.js'
import { V86ImageTypeID } from '@s4wave/sdk/vm/v86_typeid.pb.js'
import { useEntitySet } from '@s4wave/web/hooks/useEntitySet.js'
import { useRootResource } from '@s4wave/web/hooks/useRootResource.js'

import { mountCdnImageSpace, type CdnImageSpace } from './cdn-image-space.js'
import {
  v86ImageDecoder,
  v86ImageEntries,
  type V86ImageEntry,
} from './v86-images.js'

// CdnV86Catalog is the state of a CDN's published VM images: loading until
// the first listing arrives, failed with a retry, or ready with the images
// newest first.
export type CdnV86Catalog =
  | { status: 'loading' }
  | { status: 'failed'; error: Error; retry: () => void }
  | { status: 'ready'; entries: V86ImageEntry[] }

/**
 * useCdnV86Catalog follows the VM images published in the CDN cdnId. It
 * mounts the catalog Space once for the caller's lifetime and watches its
 * images, so a caller that starts it early has the list before anyone asks
 * for it, and a later publish shows without a reload.
 */
export function useCdnV86Catalog(cdnId: string): CdnV86Catalog {
  // Mount the catalog Space and open its World once per CDN.
  const catalogResource = useResource(
    useRootResource(),
    async (root: Root, signal: AbortSignal, cleanup) =>
      cleanup(await mountCdnImageSpace(root, cdnId, signal)),
    [cdnId],
  )
  const worldResource = useResource(
    catalogResource,
    async (catalog: CdnImageSpace, signal: AbortSignal, cleanup) =>
      cleanup(await catalog.space.accessWorldState(false, signal)),
    [],
  )

  // Follow the images, decoding each body once as it arrives.
  const imagesResource = useEntitySet(
    worldResource,
    { case: 'type', typeId: V86ImageTypeID },
    v86ImageDecoder,
  )
  const set = imagesResource.value
  const entries = useMemo(() => (set ? v86ImageEntries(set) : null), [set])

  // Derive the state; Retry restarts the first stage that failed.
  const error =
    catalogResource.error ?? worldResource.error ?? imagesResource.error
  if (error) {
    return {
      status: 'failed',
      error,
      retry: () => {
        if (catalogResource.error) catalogResource.retry()
        else if (worldResource.error) worldResource.retry()
        else imagesResource.retry()
      },
    }
  }
  if (!entries) return { status: 'loading' }
  return { status: 'ready', entries }
}
