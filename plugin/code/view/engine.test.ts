import { readdirSync, readFileSync } from 'node:fs'
import { join, resolve } from 'node:path'

import { describe, expect, test } from 'vitest'

import { Editor } from '../editor/editor.js'
import { PlainKeymap } from '../editor/plain.js'
import { languages } from '../highlight/languages/index.js'
import { TextDocument } from '../text/document.js'
import { spectrum } from '../theme.js'
import { Layout } from './layout.js'
import { View, metrics } from './view.js'

describe('Code engine guarantees', () => {
  test('TextDocument preserves CRLF on save while keeping lines clean of CR', () => {
    const doc = new TextDocument('alpha\r\nbeta\r\ngamma')
    expect(doc.eol).toBe('\r\n')
    expect(doc.lines).toEqual(['alpha', 'beta', 'gamma'])
    expect(doc.text()).toBe('alpha\r\nbeta\r\ngamma')

    doc.replace({ line: 1, col: 0 }, { line: 1, col: 4 }, 'BETA\r\nEXTRA')
    expect(doc.lines).toEqual(['alpha', 'BETA', 'EXTRA', 'gamma'])
    expect(doc.text()).toBe('alpha\r\nBETA\r\nEXTRA\r\ngamma')
  })

  test('View caches enclosing() by (doc.rev, head.line, head.col) across pure scroll paints', () => {
    const host = document.createElement('div')
    document.body.append(host)
    const code = ['function f() {', ...Array.from({ length: 80 }, (_, i) => `  const v${i} = (1 + 2)`), '}'].join('\n')
    const editor = new Editor(code, languages.get('ts'))
    editor.keymap = new PlainKeymap(editor)
    editor.move({ line: 1, col: 15 })
    const view = new View(host, editor, spectrum)
    try {
      const paint = () => (view as unknown as { paint(): void }).paint()
      paint()
      expect(view.enclosingScans).toBe(1)

      // Pure scroll paint: doc.rev and cursor are unchanged -> zero new bracket scans.
      view.scroller.scrollTop = 160
      paint()
      expect(view.enclosingScans).toBe(1)

      // Moving the cursor invalidates the cache -> one new scan.
      editor.move({ line: 2, col: 15 })
      paint()
      expect(view.enclosingScans).toBe(2)

      // Editing the document increments doc.rev and invalidates the cache -> one new scan.
      editor.doc.replace({ line: 2, col: 0 }, { line: 2, col: 0 }, ' ')
      paint()
      expect(view.enclosingScans).toBe(3)
    } finally {
      view.dispose()
      editor.dispose()
      host.remove()
    }
  })

  test('View and Layout respect configurable tabSize defaulting to 4', () => {
    const doc = new TextDocument('\tconst x = 1')
    const layout4 = new Layout(doc, metrics.width, 4, (s) => s.length * metrics.width)
    const layout2 = new Layout(doc, metrics.width, 2, (s) => s.length * metrics.width)
    expect(layout4.place(0, 1).x).toBe(4 * metrics.width)
    expect(layout2.place(0, 1).x).toBe(2 * metrics.width)
    layout4.dispose()
    layout2.dispose()

    const host = document.createElement('div')
    document.body.append(host)
    const editor = new Editor('\tconst x = 1', languages.get('ts'))
    editor.keymap = new PlainKeymap(editor)
    const viewDefault = new View(host, editor, spectrum)
    const viewTwo = new View(host, editor, spectrum, { tabSize: 2 })
    try {
      expect(viewDefault.root.style.getPropertyValue('--cv-tab-size')).toBe('4')
      expect(viewTwo.root.style.getPropertyValue('--cv-tab-size')).toBe('2')
    } finally {
      viewDefault.dispose()
      viewTwo.dispose()
      editor.dispose()
      host.remove()
    }
  })

  test('enforces strict downward-only layer imports', () => {
    const rank: Record<string, number> = {
      text: 0,
      highlight: 1,
      theme: 2,
      editor: 3,
      view: 4,
      static: 4,
      react: 5,
    }
    const base = resolve(import.meta.dirname, '..')
    const layerOf = (rel: string): number | null => {
      if (rel === 'theme.ts') return rank.theme
      const dir = rel.split('/')[0]
      return dir in rank ? rank[dir] : null
    }
    const walk = (dir: string, prefix = ''): string[] => {
      const out: string[] = []
      for (const entry of readdirSync(dir, { withFileTypes: true })) {
        const rel = prefix ? `${prefix}/${entry.name}` : entry.name
        if (entry.isDirectory()) out.push(...walk(join(dir, entry.name), rel))
        else if (/\.tsx?$/.test(entry.name) && !entry.name.endsWith('.test.ts') && !entry.name.endsWith('.test.tsx')) {
          out.push(rel)
        }
      }
      return out
    }
    for (const rel of walk(base)) {
      const fromRank = layerOf(rel)
      if (fromRank === null) continue
      const src = readFileSync(join(base, rel), 'utf8')
      for (const m of src.matchAll(/from\s+['"](\.\.\/[^'"]+)['"]/g)) {
        const target = m[1].replace(/^(\.\.\/)+/, '')
        const toRank = layerOf(target)
        if (toRank === null) continue
        // static/html.ts may call view/dom-painter.ts (same layer 4); no upward imports allowed.
        expect(toRank, `${rel} (layer ${fromRank}) must not import ${target} (layer ${toRank})`).toBeLessThanOrEqual(fromRank)
      }
    }
  })
})
