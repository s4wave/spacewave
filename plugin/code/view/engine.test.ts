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
    const code = [
      'function f() {',
      ...Array.from({ length: 80 }, (_, i) => `  const v${i} = (1 + 2)`),
      '}',
    ].join('\n')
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
    const layout4 = new Layout(
      doc,
      metrics.width,
      4,
      (s) => s.length * metrics.width,
    )
    const layout2 = new Layout(
      doc,
      metrics.width,
      2,
      (s) => s.length * metrics.width,
    )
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
        else if (
          /\.tsx?$/.test(entry.name) &&
          !entry.name.endsWith('.test.ts') &&
          !entry.name.endsWith('.test.tsx')
        ) {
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
        expect(
          toRank,
          `${rel} (layer ${fromRank}) must not import ${target} (layer ${toRank})`,
        ).toBeLessThanOrEqual(fromRank)
      }
    }
  })

  test('TextDocument reports accurate dirty inside onChange across edit, undo, redo, and uncommitted steps', () => {
    const doc = new TextDocument('alpha\nbeta')
    const observed: boolean[] = []
    doc.onChange(() => observed.push(doc.dirty))

    expect(doc.dirty).toBe(false)
    doc.replace({ line: 0, col: 5 }, { line: 0, col: 5 }, '!')
    expect(doc.dirty).toBe(true)
    doc.undo()
    expect(doc.dirty).toBe(false)
    doc.redo()
    expect(doc.dirty).toBe(true)
    expect(observed).toEqual([true, false, true])

    // Defense in depth: undo commits any open transaction first so edits undo in reverse order.
    doc.begin({ line: 0, col: 6 })
    doc.replace({ line: 0, col: 6 }, { line: 0, col: 6 }, '?')
    expect(doc.lines[0]).toBe('alpha!?')
    doc.undo()
    expect(doc.lines[0]).toBe('alpha!')
    doc.undo()
    expect(doc.lines[0]).toBe('alpha')
    expect(doc.dirty).toBe(false)
  })

  test('PlainKeymap supports Cmd/Ctrl+F in-viewer search in read-only and editable panes', () => {
    const editor = new Editor(
      'alpha beta\ngamma alpha\nALPHA',
      languages.get('txt'),
      true,
    )
    const keymap = new PlainKeymap(editor)
    editor.keymap = keymap

    expect(keymap.key('M-f')).toBe(true)
    expect(keymap.mode).toBe('search')
    keymap.text('alpha')
    expect(editor.query).not.toBeNull()
    expect(keymap.searchStatus()).toEqual({
      query: 'alpha',
      index: 0,
      total: 3,
    })
    expect(editor.selection()).toEqual({
      from: { line: 0, col: 0 },
      to: { line: 0, col: 5 },
    })

    expect(keymap.key('Enter')).toBe(true)
    expect(keymap.searchStatus()).toEqual({
      query: 'alpha',
      index: 1,
      total: 3,
    })
    expect(editor.selection()).toEqual({
      from: { line: 1, col: 6 },
      to: { line: 1, col: 11 },
    })

    expect(keymap.key('S-Enter')).toBe(true)
    expect(keymap.searchStatus()).toEqual({
      query: 'alpha',
      index: 0,
      total: 3,
    })

    expect(keymap.key('Escape')).toBe(true)
    expect(keymap.mode).toBe('')
    expect(keymap.searchStatus()).toBeNull()
    expect(editor.query).toBeNull()
    editor.dispose()
  })

  test('View ignores keydown when defaultPrevented or isComposing and updates readOnly in place', () => {
    const host = document.createElement('div')
    document.body.append(host)
    const editor = new Editor('hello', languages.get('txt'))
    editor.keymap = new PlainKeymap(editor)
    const view = new View(host, editor, spectrum)
    try {
      const prevented = new KeyboardEvent('keydown', {
        key: 'Enter',
        bubbles: true,
        cancelable: true,
      })
      prevented.preventDefault()
      view.input.dispatchEvent(prevented)
      expect(editor.doc.lines).toEqual(['hello'])

      const composing = new KeyboardEvent('keydown', {
        key: 'Enter',
        isComposing: true,
        bubbles: true,
        cancelable: true,
      })
      view.input.dispatchEvent(composing)
      expect(editor.doc.lines).toEqual(['hello'])

      view.setReadOnly(true)
      expect(editor.readOnly).toBe(true)
      expect(view.input.readOnly).toBe(true)
      // Entering Cmd+F search in read-only mode unlocks the proxy so typing works.
      view.input.dispatchEvent(
        new KeyboardEvent('keydown', {
          key: 'f',
          ctrlKey: true,
          bubbles: true,
          cancelable: true,
        }),
      )
      expect(editor.keymap.mode).toBe('search')
      expect(view.input.readOnly).toBe(false)
    } finally {
      view.dispose()
      editor.dispose()
      host.remove()
    }
  })

  test('PlainKeymap search cache two-size scaling (1,000 vs 100,000 lines) skips rescans on Next/Prev', () => {
    const runAtSize = (lineCount: number) => {
      // Spread 40 matches evenly across the file so stepping exercises wrap-around too.
      const stride = Math.floor(lineCount / 40)
      const lines = Array.from({ length: lineCount }, (_, i) =>
        i % stride === 0
          ? `const target_${i} = needleToken(${i})`
          : `const filler_${i} = ${i}`,
      )
      const editor = new Editor(lines.join('\n'), languages.get('ts'))
      const keymap = new PlainKeymap(editor)
      editor.keymap = keymap

      // Initial search scans once and caches every match position for (doc.rev, query).
      keymap.openSearch()
      keymap.setSearch('NEEDLETOKEN')
      const initialStatus = keymap.searchStatus()
      const scansAfterQuery = keymap.searchScans
      expect(scansAfterQuery).toBe(1)
      expect(initialStatus?.index).toBe(0)
      expect(initialStatus?.total).toBe(40)

      // Stepping forward and backward 80 times performs zero full-document rescans.
      const t0 = performance.now()
      for (let i = 1; i <= 45; i++) {
        keymap.stepSearch(1)
        expect(keymap.searchStatus()?.index).toBe(i % 40)
      }
      for (let i = 44; i >= 10; i--) {
        keymap.stepSearch(-1)
        expect(keymap.searchStatus()?.index).toBe(i % 40)
      }
      const stepMs = performance.now() - t0
      const scansAfterSteps = keymap.searchScans

      // Editing the document invalidates the cache on the next step and refreshes totals.
      editor.doc.replace(
        { line: 1, col: 0 },
        { line: 1, col: 0 },
        '// needleToken extra\n',
      )
      keymap.stepSearch(1)
      const statusAfterEdit = keymap.searchStatus()
      const scansAfterEdit = keymap.searchScans

      // Changing the query replaces the cached entry, and closing clears highlights.
      keymap.setSearch('filler_5 =')
      const statusNewQuery = keymap.searchStatus()
      const scansAfterNewQuery = keymap.searchScans
      keymap.closeSearch()
      editor.dispose()

      return {
        scansAfterQuery,
        scansAfterSteps,
        stepMs,
        statusAfterEdit,
        scansAfterEdit,
        statusNewQuery,
        scansAfterNewQuery,
      }
    }

    const small = runAtSize(1_000)
    const large = runAtSize(100_000)

    expect(small.scansAfterSteps).toBe(1)
    expect(large.scansAfterSteps).toBe(1)
    expect(small.scansAfterEdit).toBe(2)
    expect(large.scansAfterEdit).toBe(2)
    expect(small.statusAfterEdit?.total).toBe(41)
    expect(large.statusAfterEdit?.total).toBe(41)
    expect(small.scansAfterNewQuery).toBe(3)
    expect(large.scansAfterNewQuery).toBe(3)
    expect(small.statusNewQuery).toEqual({
      query: 'filler_5 =',
      index: 0,
      total: 1,
    })
    expect(large.statusNewQuery).toEqual({
      query: 'filler_5 =',
      index: 0,
      total: 1,
    })
    expect(large.stepMs).toBeLessThan(20)
  })

  test('PlainKeymap search cache stays bounded and accurate past the 10,000-match cap', () => {
    const lines = Array.from({ length: 10_500 }, (_, i) => `hit_${i}`)
    const editor = new Editor(lines.join('\n'), languages.get('txt'), true)
    const keymap = new PlainKeymap(editor)
    editor.keymap = keymap

    keymap.openSearch()
    keymap.setSearch('hit')
    expect(keymap.searchScans).toBe(1)
    expect(keymap.searchStatus()).toEqual({
      query: 'hit',
      index: 0,
      total: 10_000,
    })

    // Stepping inside the first 10,000 matches reuses the cached prefix without rescanning.
    keymap.stepSearch(1)
    expect(keymap.searchScans).toBe(1)
    expect(keymap.searchStatus()).toEqual({
      query: 'hit',
      index: 1,
      total: 10_000,
    })

    // Jumping past the 10,000th match reports index -1 while keeping searchScans at 1.
    editor.anchor = null
    editor.move({ line: 10_100, col: 0 })
    keymap.stepSearch(1)
    expect(keymap.searchScans).toBe(1)
    expect(keymap.searchStatus()).toEqual({
      query: 'hit',
      index: -1,
      total: 10_000,
    })
    expect(editor.selection()).toEqual({
      from: { line: 10_101, col: 0 },
      to: { line: 10_101, col: 3 },
    })
    editor.dispose()
  })
})
