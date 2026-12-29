import { execFileSync } from 'node:child_process'
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'

import { describe, expect, test } from 'vitest'

import { languages } from '../highlight/languages/index.js'
import { tokenize } from '../highlight/lines.js'
import { spectrum } from '../theme.js'
import { codeBlockHtml, codeHtml } from './html.js'
import { diffTexts, parsePatch } from './patch.js'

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
    expect(
      html
        .replace(/<[^>]+>/g, '')
        .replaceAll('&lt;', '<')
        .replaceAll('&gt;', '>')
        .replaceAll('&amp;', '&'),
    ).toBe(code)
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
    expect(
      rendered
        .replace(/<[^>]+>/g, '')
        .replaceAll('&lt;', '<')
        .replaceAll('&gt;', '>')
        .replaceAll('&amp;', '&'),
    ).toBe(code)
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
})
