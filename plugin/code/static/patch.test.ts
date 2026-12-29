import { execFileSync } from 'node:child_process'
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'

import { describe, expect, test } from 'vitest'

import { languages } from '../highlight/languages/index.js'
import { tokenize } from '../highlight/lines.js'
import { codeHtml } from './html.js'
import { parsePatch } from './patch.js'

describe('static html and patch', () => {
  test('a patch with full context highlights each side as the whole file', () => {
    const before = readFileSync(resolve(import.meta.dirname, '../view/view.ts'), 'utf8')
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
        execFileSync('git', ['diff', '--no-index', '-U100000', a, b], { encoding: 'utf8' })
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
      hunk.lines.filter((l) => l.kind !== skip).map(({ text, tokens }) => ({ text, tokens }))
    const whole = (text: string) => tokenize(text.replace(/\n$/, '').split('\n'), ts)
    expect(side('removed')).toEqual(whole(after))
    expect(side('added').map((l) => l.text)).toEqual(whole(before).map((l) => l.text))
    const marked = hunk.lines.filter((l) => l.kind === 'removed' && l.changed)
    expect(marked.length).toBeGreaterThan(5)
    expect(marked.every((l) => l.text.slice(...l.changed!).includes('Width'))).toBe(true)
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
})
