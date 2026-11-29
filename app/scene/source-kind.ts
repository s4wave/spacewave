import {
  getMimeType,
  isVideoMimeType,
} from '@s4wave/web/hooks/useUnixFSHandle.js'

/**
 * SPLAT_FORMATS are the extensions of the splat files Make a splat tiles
 * without training, as SplatFormats in sdk/scene/capture/source.go lists
 * them.
 */
export const SPLAT_FORMATS = ['.ply', '.spz', '.splat', '.ksplat', '.sog']

/**
 * SourceKind is what Make a splat does with a file: train a splat from a
 * video on a graphics card, or tile a splat file on any Forge Worker.
 */
export type SourceKind = 'video' | 'splat'

/** sourceKind returns what Make a splat does with the file name, or null. */
export function sourceKind(name: string): SourceKind | null {
  const lower = name.toLowerCase()
  if (SPLAT_FORMATS.some((ext) => lower.endsWith(ext))) return 'splat'
  return isVideoMimeType(getMimeType(name)) ? 'video' : null
}
