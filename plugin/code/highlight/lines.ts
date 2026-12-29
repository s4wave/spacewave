import { Kind } from './kind.js'
import { push, type Language, type Tokens } from './language.js'

/** maxTokenizeLength bounds per-line lexing so multi-megabyte single lines stay responsive. */
export const maxTokenizeLength = 20_000

/** Line is a line of text and its tokens. */
export interface Line {
  text: string
  tokens: Tokens
}

/** tokenize highlights text that will not change: a code block, a diff side, a page built ahead of time. */
export function tokenize(lines: string[], language: Language): Line[] {
  let state = language.start
  return lines.map((text) => {
    const tokens: Tokens = []
    if (text.length > maxTokenizeLength) {
      push(tokens, text.length, Kind.Text)
    } else {
      state = language.line(text, state, tokens)
    }
    return { text, tokens }
  })
}
