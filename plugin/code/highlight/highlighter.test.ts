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
const random = (n: number) =>
  (seed = (seed * 1103515245 + 12345) & 0x7fffffff) % n
const bits = [
  '/*',
  '*/',
  '`',
  '${',
  '}',
  '"',
  "'",
  '\n',
  '\n\n',
  '(',
  ')',
  '{',
  'let x = 1',
  '// a',
  '```ts\n',
  '```\n',
  '<script>',
  '</script>',
  '\\',
  '#+begin_src go\n',
  '#+end_src\n',
  'r#"',
  '"#',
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
        const doc = new TextDocument(
          Array.from({ length: 40 }, () => bits[random(bits.length)]).join(' '),
        )
        const h = new Highlighter(doc, languages.get(id))
        for (let step = 0; step < 25; step++) {
          const from = doc.clamp({
            line: random(doc.lines.length),
            col: random(20),
          })
          const to = doc.clamp({ line: from.line + random(3), col: random(20) })
          const [a, b] =
            from.line < to.line || from.col <= to.col ? [from, to] : [to, from]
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
          if (random(5) === 0)
            expect(dump(h, doc)).toBe(
              dump(new Highlighter(doc, languages.get(id)), doc),
            )
        }
        expect(dump(h, doc)).toBe(
          dump(new Highlighter(doc, languages.get(id)), doc),
        )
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
    const lines = tokenize(
      ['TODO: ship engine', 'plain line'],
      registry.get('todo'),
    )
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

  test('depth() prefix cache matches brute-force scan across edits and multiline states', () => {
    // Compute reference depth directly from line bracket summaries.
    const bruteDepth = (h: Highlighter, line: number): number => {
      let depth = 0
      for (let i = 0; i < line; i++) {
        const { net, low } = h.bracketsOf(i)
        const min = depth + low
        depth += net
        if (min < 0) depth -= min
      }
      return depth
    }

    const lines = [
      'function demo() {',
      '  const a = [1, (2 + 3)]',
      '  /* open comment with ((((',
      '  still comment ))))',
      '  close comment */',
      '  const s = `template ${foo({ x: 1 })}`',
      '  )) unmatched closers (',
      '}',
    ]
    const doc = new TextDocument(lines.join('\n'))
    const h = new Highlighter(doc, languages.get('ts'))
    const checkAll = () => {
      for (let i = 0; i < doc.lines.length; i++) {
        expect(h.depth(i)).toBe(bruteDepth(h, i))
      }
    }

    // Verify before advance, after partial advance, and after full warmup.
    checkAll()
    h.advance(3, Infinity)
    checkAll()
    h.advance(doc.lines.length, Infinity)
    checkAll()

    // Toggle multiline comment opener and closer, edit brackets, insert/delete lines, and undo.
    doc.replace({ line: 2, col: 2 }, { line: 2, col: 4 }, '//')
    h.advance(doc.lines.length, Infinity)
    checkAll()

    doc.replace({ line: 1, col: 0 }, { line: 1, col: 0 }, '(((\n{\n')
    h.advance(4, Infinity)
    checkAll()
    h.advance(doc.lines.length, Infinity)
    checkAll()

    doc.replace({ line: 0, col: 0 }, { line: 3, col: 0 }, '')
    h.advance(doc.lines.length, Infinity)
    checkAll()

    doc.undo()
    h.advance(doc.lines.length, Infinity)
    checkAll()
    h.dispose()
  })

  test('depth() two-size scaling (1,000 vs 100,000 lines) stays O(1) per paint frame', () => {
    const measure = (lineCount: number) => {
      // Build a nested TypeScript file with multiline comments and brackets.
      const lines = Array.from({ length: lineCount }, (_, i) => {
        if (i % 50 === 0) return '/* comment ( */'
        if (i % 10 === 0) return `function f${i}(a: number) {`
        if (i % 10 === 9) return '}'
        return `  const v${i} = (a + ${i})`
      })
      const doc = new TextDocument(lines.join('\n'))
      const h = new Highlighter(doc, languages.get('ts'))
      h.advance(doc.lines.length, Infinity)

      // Repeated paint frames near the bottom perform zero depth rescans.
      const scansAfterWarmup = h.depthScans
      const bottom = lineCount - 40
      const t0 = performance.now()
      let sum = 0
      for (let i = 0; i < 500; i++) {
        sum += h.depth(bottom + (i % 20))
      }
      const paintMs = performance.now() - t0
      const scansDuringScroll = h.depthScans - scansAfterWarmup

      // Editing a line near the bottom (both non-bracket and bracket edits) stays O(1).
      const editLine = lineCount - 5
      doc.replace({ line: editLine, col: 2 }, { line: editLine, col: 2 }, 'x')
      h.advance(doc.lines.length, Infinity)
      const scansBeforeBracketEdit = h.depthScans
      doc.replace({ line: editLine, col: 2 }, { line: editLine, col: 2 }, '({')
      h.advance(doc.lines.length, Infinity)
      const depthAtBottom = h.depth(bottom)
      const depthAfterEdit = h.depth(editLine + 1)
      const scansDuringBottomEdit = h.depthScans - scansBeforeBracketEdit
      h.dispose()

      return {
        sum,
        paintMs,
        scansDuringScroll,
        scansDuringBottomEdit,
        depthAtBottom,
        depthAfterEdit,
      }
    }

    const small = measure(1_000)
    const large = measure(100_000)

    expect(small.scansDuringScroll).toBe(0)
    expect(large.scansDuringScroll).toBe(0)
    expect(small.scansDuringBottomEdit).toBe(0)
    expect(large.scansDuringBottomEdit).toBe(0)
    expect(large.depthAfterEdit).toBe(small.depthAfterEdit)
    expect(large.paintMs).toBeLessThan(20)
  })

  test('html and markdown highlight multi-line comments and --!> end tags', () => {
    // HTML comments close on both --> and HTML5 --!>, restoring normal tag highlighting after.
    const htmlLines = tokenize(
      ['<!-- first', 'second --!><div>ok</div>', '<!-- a --><span>x</span>'],
      languages.get('html'),
    )
    expect(htmlLines[0].tokens).toEqual([10, Kind.Comment])
    expect(htmlLines[1].tokens.slice(0, 2)).toEqual([11, Kind.Comment])
    expect(htmlLines[1].tokens).toContain(Kind.Tag)
    expect(htmlLines[2].tokens.slice(0, 2)).toEqual([10, Kind.Comment])
    expect(htmlLines[2].tokens).toContain(Kind.Tag)

    // Markdown comments span newlines and close on either --> or --!>.
    const mdLines = tokenize(
      ['<!-- open', 'middle line', 'close --!>', '# Heading'],
      languages.get('markdown'),
    )
    expect(mdLines[0].tokens).toEqual([9, Kind.Comment])
    expect(mdLines[1].tokens).toEqual([11, Kind.Comment])
    expect(mdLines[2].tokens).toEqual([10, Kind.Comment])
    expect(mdLines[3].tokens).toEqual([9, Kind.Heading])
  })
})
