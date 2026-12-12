import type { FSHandle } from '@s4wave/sdk/unixfs/handle.js'
import { unixFSHandleTextContentMaxBytes } from '@s4wave/web/hooks/useUnixFSHandle.js'

import { decodeText, type TextContent } from './text-file.js'

/**
 * readTextContent reads the file as text, up to the read limit. A file cut at
 * the limit, or a whole file that is not valid UTF-8, is a preview decoded
 * with replacements.
 */
export async function readTextContent(
  handle: FSHandle,
  signal: AbortSignal,
): Promise<TextContent> {
  // Read one byte past the limit to know whether the file is whole.
  const max = unixFSHandleTextContentMaxBytes
  const result = await handle.readAt(0n, BigInt(max + 1), signal)
  const cut = !result.eof || result.data.length > max
  const data = cut ? result.data.subarray(0, max) : result.data
  return { ...decodeText(data, cut), version: result.version }
}
