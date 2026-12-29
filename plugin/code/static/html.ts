import type { Language } from '../highlight/language.js'
import { Kind } from '../highlight/kind.js'
import { tokenize } from '../highlight/lines.js'
import { html } from '../view/dom-painter.js'

/** codeHtml renders code as the inside of a <pre>. It needs no DOM, so a build script can call it. */
export function codeHtml(code: string, language: Language, depths: string[]): string {
  let depth = 0
  return tokenize(code.split(/\r?\n/), language).map((line) => {
    const out = html({ line: 0, ...line, depth, marks: [] }, depths)
    for (let i = 1; i < line.tokens.length; i += 2) {
      if (line.tokens[i] === Kind.Open) depth++
      else if (line.tokens[i] === Kind.Close) depth = Math.max(0, depth - 1)
    }
    return out
  }).join('\n')
}
