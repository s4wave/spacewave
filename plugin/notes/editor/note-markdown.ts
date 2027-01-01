import {
  $convertFromMarkdownString,
  $convertToMarkdownString,
  TRANSFORMERS,
  type Transformer,
} from '@lexical/markdown'

import { SPACEWAVE_EMBED_TRANSFORMER } from './SpacewaveEmbedNode.js'

/** NOTE_TRANSFORMERS are the Markdown forms the note editor reads and writes. */
export const NOTE_TRANSFORMERS: Transformer[] = [
  ...TRANSFORMERS,
  SPACEWAVE_EMBED_TRANSFORMER,
]

/** $importNote replaces the editor's blocks with a note body. */
export function $importNote(body: string) {
  $convertFromMarkdownString(body, NOTE_TRANSFORMERS, undefined, true)
}

/** $exportNote returns the editor's blocks as a note body. */
export function $exportNote(): string {
  return $convertToMarkdownString(NOTE_TRANSFORMERS, undefined, true)
}
