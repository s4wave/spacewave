import { execFileSync } from 'node:child_process'
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'

import { describe, expect, test } from 'vitest'

import { languages } from '../highlight/languages/index.js'
import { tokenize } from '../highlight/lines.js'
import { spectrum } from '../theme.js'
import { codeBlockHtml, codeHtml } from './html.js'
import { diffTexts, parsePatch, type Hunk } from './patch.js'

// extractHtmlText strips HTML tags in a linear scan and decodes the entities
// emitted by codeHtml and codeBlockHtml.
function extractHtmlText(markup: string): string {
  let text = ''
  let inTag = false
  for (let i = 0; i < markup.length; i++) {
    const ch = markup[i]
    if (ch === '<') {
      inTag = true
    } else if (ch === '>' && inTag) {
      inTag = false
    } else if (!inTag) {
      text += ch
    }
  }
  return text.replace(/&(lt|gt|amp);/g, (_, name: string) =>
    name === 'lt' ? '<' : name === 'gt' ? '>' : '&',
  )
}

describe('static html and patch', () => {
  test('a patch with full context highlights each side as the whole file', () => {
    const before = readFileSync(
      resolve(import.meta.dirname, '../view/view.ts'),
      'utf8',
    )
    // Open a comment on one side only: it must not leak into the other.
    const after = before
      .replace('  focus(): void {', '  /* moved\n  -- x\n  */ focus(): void {')
      .replaceAll('gutterWidth', 'gutter')
    const dir = mkdtempSync(join(tmpdir(), 'cv-patch-'))
    const a = join(dir, 'a.ts')
    const b = join(dir, 'b.ts')
    let patch = ''
    try {
      writeFileSync(a, before)
      writeFileSync(b, after)
      try {
        execFileSync('git', ['diff', '--no-index', '-U100000', a, b], {
          encoding: 'utf8',
        })
      } catch (err: unknown) {
        patch = (err as { stdout?: string }).stdout ?? ''
      }
    } finally {
      rmSync(dir, { recursive: true, force: true })
    }
    const ts = languages.get('ts')
    const [hunk, ...rest] = parsePatch(patch, ts)
    expect(rest).toEqual([])
    const side = (skip: string) =>
      hunk.lines
        .filter((l) => l.kind !== skip)
        .map(({ text, tokens }) => ({ text, tokens }))
    const whole = (text: string) =>
      tokenize(text.replace(/\n$/, '').split('\n'), ts)
    expect(side('removed')).toEqual(whole(after))
    expect(side('added').map((l) => l.text)).toEqual(
      whole(before).map((l) => l.text),
    )
    const marked = hunk.lines.filter((l) => l.kind === 'removed' && l.changed)
    expect(marked.length).toBeGreaterThan(5)
    expect(
      marked.every((l) => l.text.slice(...l.changed!).includes('Width')),
    ).toBe(true)
  })

  test('a removed line that reads like a header stays in its hunk', () => {
    const [hunk] = parsePatch(
      '--- a/x.sql\r\n+++ b/x.sql\r\n@@ -1,2 +1,1 @@ top\r\n--- old\r\n select 1;\r\n\\ No newline at end of file\r\n',
      languages.get('sql'),
    )
    expect(hunk.lines.map((l) => [l.kind, l.text])).toEqual([
      ['removed', '-- old'],
      ['same', 'select 1;'],
    ])
  })

  test('static html escapes and keeps every character including CRLF input', () => {
    const code = 'const a = "<b>&" // }\nf({ x: [1] })'
    const crlf = code.replaceAll('\n', '\r\n')
    const html = codeHtml(crlf, languages.get('ts'), ['', '', '', ''])
    expect(html).not.toContain('<b>')
    expect(html).toContain('&lt;b&gt;&amp;')
    expect(extractHtmlText(html)).toBe(code)
    expect(html).toContain('d2')
  })

  test('codeBlockHtml renders spectrum colors and avoids raw blank lines', () => {
    const code = 'const a = "<b>"\n\nconst b = 42'
    const rendered = codeBlockHtml(
      code.replaceAll('\n', '\r\n'),
      languages.get('ts'),
      spectrum,
    )
    expect(rendered).toContain('class="cv-code"')
    expect(rendered).toContain(`background-color:${spectrum.background}`)
    expect(rendered).toContain('#5ad4e6')
    expect(rendered).toContain('#fce566')
    expect(rendered).not.toContain('\n\n')
    expect(rendered).not.toContain('<b>')
    expect(rendered).toContain('&lt;b&gt;')
    expect(extractHtmlText(rendered)).toBe(code)
  })

  test('diffTexts builds unified hunks with full-file highlighting and inline marks', () => {
    // Open a multiline comment before a later hunk to confirm full-file state.
    const before = [
      '/* block comment',
      'line 2',
      'line 3',
      'line 4',
      'line 5',
      'still comment oldName',
      '*/',
      'const keep = 1',
    ].join('\n')
    const after = before.replace('oldName', 'newName')

    const hunks = diffTexts(before, after, languages.get('ts'), 2)
    expect(hunks).toHaveLength(1)
    expect(hunks[0].range).toBe('@@ -4,5 +4,5 @@')
    const removed = hunks[0].lines.find((l) => l.kind === 'removed')
    const added = hunks[0].lines.find((l) => l.kind === 'added')
    expect(removed?.text).toBe('still comment oldName')
    expect(added?.text).toBe('still comment newName')
    expect(removed?.text.slice(...removed.changed!)).toBe('old')
    expect(added?.text.slice(...added.changed!)).toBe('new')

    // Compare full-file tokens so block-comment state is preserved inside the hunk.
    const wholeBefore = tokenize(before.split('\n'), languages.get('ts'))
    expect(removed?.tokens).toEqual(wholeBefore[5].tokens)
  })

  test('diffTexts handles empty sides, identical inputs, and separate hunks', () => {
    const ts = languages.get('ts')
    expect(diffTexts('same\n', 'same\n', ts)).toEqual([])

    const added = diffTexts('', 'const a = 1\nconst b = 2\n', ts)
    expect(added).toHaveLength(1)
    expect(added[0].lines.map((l) => [l.kind, l.before, l.after])).toEqual([
      ['added', null, 1],
      ['added', null, 2],
    ])

    const deleted = diffTexts('const a = 1\n', '', ts)
    expect(deleted).toHaveLength(1)
    expect(deleted[0].lines.map((l) => [l.kind, l.before, l.after])).toEqual([
      ['removed', 1, null],
    ])

    // Two edits separated by 10 unchanged lines produce two separate hunks.
    const base = Array.from({ length: 16 }, (_, i) => `const v${i} = ${i}`)
    const next = [...base]
    next[1] = 'const v1 = 101'
    next[14] = 'const v14 = 114'
    const split = diffTexts(base.join('\n'), next.join('\n'), ts, 2)
    expect(split).toHaveLength(2)
  })

  test('diffTexts produces minimal edit scripts that reconstruct target text across 200 random pairs', () => {
    // Reconstruct target lines by applying hunks to beforeLines and checking context.
    const applyHunks = (beforeLines: string[], hunks: Hunk[]): string[] => {
      const out: string[] = []
      let cursor = 0
      for (const hunk of hunks) {
        const firstBefore = hunk.lines.find((l) => l.before !== null)?.before
        const start = firstBefore != null ? firstBefore - 1 : cursor
        while (cursor < start) out.push(beforeLines[cursor++])
        for (const line of hunk.lines) {
          if (line.kind === 'same') {
            expect(beforeLines[cursor]).toBe(line.text)
            out.push(line.text)
            cursor++
          } else if (line.kind === 'removed') {
            expect(beforeLines[cursor]).toBe(line.text)
            cursor++
          } else {
            out.push(line.text)
          }
        }
      }
      while (cursor < beforeLines.length) out.push(beforeLines[cursor++])
      return out
    }

    // Compute exact minimal edit distance via DP LCS on small arrays.
    const exactDistance = (a: string[], b: string[]): number => {
      const dp = Array.from(
        { length: a.length + 1 },
        () => new Int32Array(b.length + 1),
      )
      for (let i = a.length - 1; i >= 0; i--) {
        for (let j = b.length - 1; j >= 0; j--) {
          dp[i][j] =
            a[i] === b[j]
              ? dp[i + 1][j + 1] + 1
              : Math.max(dp[i + 1][j], dp[i][j + 1])
        }
      }
      return a.length + b.length - 2 * dp[0][0]
    }

    let seed = 42
    const nextInt = (max: number) =>
      (seed = (seed * 1103515245 + 12345) & 0x7fffffff) % max
    const vocab = ['a', 'b', 'c', 'd', 'e', '']
    const txt = languages.get('txt')

    for (let round = 0; round < 200; round++) {
      const n = nextInt(25)
      const m = nextInt(25)
      const beforeLines = Array.from(
        { length: n },
        () => vocab[nextInt(vocab.length)],
      )
      const afterLines = Array.from(
        { length: m },
        () => vocab[nextInt(vocab.length)],
      )
      const before = n === 0 ? '' : `${beforeLines.join('\n')}\n`
      const after = m === 0 ? '' : `${afterLines.join('\n')}\n`

      const hunks = diffTexts(before, after, txt, 2)
      expect(applyHunks(beforeLines, hunks)).toEqual(afterLines)

      const edits = hunks.reduce(
        (sum, hunk) =>
          sum + hunk.lines.filter((line) => line.kind !== 'same').length,
        0,
      )
      expect(edits).toBe(exactDistance(beforeLines, afterLines))
    }
  })

  test('diffTexts bounds Int32Array working memory on large diverging diffs (1,000 vs 10,000 lines)', () => {
    // Track Int32Array byte allocations made during diffTexts deterministically.
    const measureInt32Bytes = (fn: () => Hunk[]) => {
      const OriginalInt32Array = globalThis.Int32Array
      let allocatedBytes = 0
      const TrackedInt32Array = new Proxy(OriginalInt32Array, {
        construct(target, args, newTarget) {
          const instance = Reflect.construct(
            target,
            args,
            newTarget,
          ) as Int32Array
          allocatedBytes += instance.byteLength
          return instance
        },
      })
      globalThis.Int32Array = TrackedInt32Array
      try {
        const hunks = fn()
        return { hunks, allocatedBytes }
      } finally {
        globalThis.Int32Array = OriginalInt32Array
      }
    }

    const applyHunks = (beforeLines: string[], hunks: Hunk[]): string[] => {
      const out: string[] = []
      let cursor = 0
      for (const hunk of hunks) {
        const firstBefore = hunk.lines.find((l) => l.before !== null)?.before
        const start = firstBefore != null ? firstBefore - 1 : cursor
        while (cursor < start) out.push(beforeLines[cursor++])
        for (const line of hunk.lines) {
          if (line.kind === 'same') {
            out.push(line.text)
            cursor++
          } else if (line.kind === 'removed') {
            cursor++
          } else {
            out.push(line.text)
          }
        }
      }
      while (cursor < beforeLines.length) out.push(beforeLines[cursor++])
      return out
    }

    const txt = languages.get('txt')

    // Case 1: 1,000-line diverging diff (D = 2,000, inside maxMyersDistance).
    const before1k = Array.from({ length: 1_000 }, (_, i) => `old_${i}`)
    const after1k = Array.from({ length: 1_000 }, (_, i) => `new_${i}`)
    const res1k = measureInt32Bytes(() =>
      diffTexts(`${before1k.join('\n')}\n`, `${after1k.join('\n')}\n`, txt, 2),
    )
    expect(applyHunks(before1k, res1k.hunks)).toEqual(after1k)
    expect(res1k.allocatedBytes).toBeLessThanOrEqual(64 * 1024)

    // Case 2: 4,000-line diverging diff (D = 8,000, triggers maxMyersDistance fallback).
    const before4k = Array.from({ length: 4_000 }, (_, i) => `before_${i}`)
    const after4k = Array.from({ length: 4_000 }, (_, i) => `after_${i}`)
    const res4k = measureInt32Bytes(() =>
      diffTexts(`${before4k.join('\n')}\n`, `${after4k.join('\n')}\n`, txt, 2),
    )
    expect(applyHunks(before4k, res4k.hunks)).toEqual(after4k)
    expect(res4k.allocatedBytes).toBeLessThanOrEqual(64 * 1024)

    // Case 3: 10,000-line file with 1,000 scattered edits (D = 2,000, deep recursion).
    const before10k = Array.from({ length: 10_000 }, (_, i) => `line_${i}`)
    const after10k = before10k.map((line, i) =>
      i % 10 === 0 ? `changed_${i}` : line,
    )
    const res10k = measureInt32Bytes(() =>
      diffTexts(
        `${before10k.join('\n')}\n`,
        `${after10k.join('\n')}\n`,
        txt,
        2,
      ),
    )
    expect(applyHunks(before10k, res10k.hunks)).toEqual(after10k)
    expect(res10k.allocatedBytes).toBeLessThanOrEqual(64 * 1024)
  })
})
