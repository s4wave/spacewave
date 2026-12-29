// Incremental highlighting must equal highlighting the whole file, whatever
// the order of edits and partial runs.
import { describe, expect, test } from 'vitest'

import { Highlighter } from './highlighter.js'
import { Kind } from './kind.js'
import { push, type Language } from './language.js'
import { languages } from './languages/index.js'
import { maxTokenizeLength, tokenize } from './lines.js'
import { Languages } from './registry.js'
import { TextDocument } from '../text/document.js'

let seed = 7
const random = (n: number) => (seed = (seed * 1103515245 + 12345) & 0x7fffffff) % n
const bits = [
  '/*', '*/', '`', '${', '}', '"', "'", '\n', '\n\n', '(', ')', '{',
  'let x = 1', '// a', '```ts\n', '```\n', '<script>', '</script>', '\\',
  '#+begin_src go\n', '#+end_src\n', 'r#"', '"#',
]

function dump(h: Highlighter, doc: TextDocument): string {
  h.advance(doc.lines.length, Infinity)
  return doc.lines
    .map((_, i) => {
      const t: number[] = []
      h.tokens(i, t)
      return `${h.depth(i)}|${t}`
    })
    .join('\n')
}

describe('Highlighter', () => {
  for (const id of ['typescript', 'markdown', 'org', 'html', 'blood']) {
    test(`${id}: incremental equals full`, () => {
      for (let round = 0; round < 60; round++) {
        const doc = new TextDocument(Array.from({ length: 40 }, () => bits[random(bits.length)]).join(' '))
        const h = new Highlighter(doc, languages.get(id))
        for (let step = 0; step < 25; step++) {
          const from = doc.clamp({ line: random(doc.lines.length), col: random(20) })
          const to = doc.clamp({ line: from.line + random(3), col: random(20) })
          const [a, b] = from.line < to.line || from.col <= to.col ? [from, to] : [to, from]
          if (random(8) === 0) doc.undo()
          else doc.replace(a, b, random(3) ? bits[random(bits.length)] : '')
          if (random(3) === 0) h.advance(random(doc.lines.length), Infinity)
          // Leave a rerun half finished, then make an edit above it that changes no state.
          if (random(4) === 0) {
            h.advance(doc.lines.length, Infinity)
            const line = random(doc.lines.length)
            doc.replace({ line, col: 0 }, { line, col: 0 }, bits[random(6)])
            h.advance(line + 1 + random(6), Infinity)
            const above = random(line + 3)
            const at = doc.clamp({ line: above, col: 0 })
            doc.replace(at, at, ' ')
          }
          if (random(5) === 0) expect(dump(h, doc)).toBe(dump(new Highlighter(doc, languages.get(id)), doc))
        }
        expect(dump(h, doc)).toBe(dump(new Highlighter(doc, languages.get(id)), doc))
      }
    })
  }

  test('pluggable Language interface registers and highlights custom languages', () => {
    const custom: Language = {
      id: 'todo-custom',
      start: {},
      line(text, state, out) {
        if (text.startsWith('TODO:')) {
          push(out, 5, Kind.Keyword)
          push(out, text.length, Kind.String)
        } else {
          push(out, text.length, Kind.Text)
        }
        return state
      },
    }
    const registry = new Languages().add(custom, ['todo'])
    expect(registry.forPath('notes.todo')).toBe(custom)
    const lines = tokenize(['TODO: ship engine', 'plain line'], registry.get('todo'))
    expect(lines[0].tokens).toEqual([5, Kind.Keyword, 17, Kind.String])
    expect(lines[1].tokens).toEqual([10, Kind.Text])
  })

  test('multi-megabyte single line stays responsive without stalling lexing', () => {
    const chunk = 'const x = "hello"; '
    const huge = chunk.repeat(Math.ceil(2_100_000 / chunk.length))
    expect(huge.length).toBeGreaterThan(2_000_000)
    expect(huge.length).toBeGreaterThan(maxTokenizeLength)

    const start = performance.now()
    const doc = new TextDocument(huge)
    const h = new Highlighter(doc, languages.get('ts'))
    h.advance(doc.lines.length, Infinity)
    const tokens: number[] = []
    h.tokens(0, tokens)
    doc.replace({ line: 0, col: 0 }, { line: 0, col: 5 }, 'let')
    h.advance(doc.lines.length, Infinity)
    const elapsed = performance.now() - start

    expect(tokens).toEqual([huge.length, Kind.Text])
    expect(doc.lines[0].startsWith('let x = ')).toBe(true)
    expect(elapsed).toBeLessThan(250)
  })
})
