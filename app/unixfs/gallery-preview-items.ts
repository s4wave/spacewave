import { buildUnixFSFileInlineURL } from './download.js'
import type { UnixFSGalleryCandidate } from './gallery.js'

export interface GalleryPreviewItem {
  path: string
  name: string
  label: string
  mimeType: string
  previewURL?: string
}

export interface LightboxSource {
  spaceId: string | null
  sessionIndex: number | null
  unixfsId: string
  httpPathPrefix: string
}

/**
 * galleryPreviewItems maps the index's images to tiles, each with an inline
 * preview URL when the pane has a session and Space to read it through.
 * Session indexes start at 1, so 0 is the context's "no session".
 */
export function galleryPreviewItems(
  items: UnixFSGalleryCandidate[],
  { spaceId, sessionIndex, unixfsId, httpPathPrefix }: LightboxSource,
): GalleryPreviewItem[] {
  return items.map((item) => ({
    path: item.path,
    name: item.name,
    label: item.label,
    mimeType: item.mimeType,
    previewURL:
      !sessionIndex || !spaceId
        ? undefined
        : buildUnixFSFileInlineURL(
            sessionIndex,
            spaceId,
            unixfsId,
            item.path,
            httpPathPrefix,
          ),
  }))
}
