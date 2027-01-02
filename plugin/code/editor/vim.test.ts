import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, test } from 'vitest'

import { plain } from '../highlight/registry.js'
import { Editor } from './editor.js'
import { Vim, createRegisterStore, createVimKeymap } from './vim.js'

function send(keymap: Vim, keys: string[]): void {
  for (const k of keys) {
    if (!keymap.key(k)) keymap.text(k)
  }
}

describe('Vim keymap', () => {
  test('isolates registers per Vim instance by default and shares injected stores', () => {
    const edA = new Editor('alpha\nbeta', plain)
    const vimA = new Vim(edA)
    edA.keymap = vimA

    const edB = new Editor('one\ntwo', plain)
    const vimB = new Vim(edB)
    edB.keymap = vimB

    // Yank first line in pane A, then try to put in pane B: isolated by default.
    send(vimA, ['y', 'y'])
    send(vimB, ['p'])
    expect(edB.doc.text()).toBe('one\ntwo')

    // With a shared RegisterStore, yanking in pane C pastes into pane D.
    const shared = createRegisterStore()
    const edC = new Editor('first\nsecond', plain)
    const vimC = createVimKeymap({ registers: shared })(edC) as Vim
    edC.keymap = vimC

    const edD = new Editor('target', plain)
    const vimD = createVimKeymap({ registers: shared })(edD) as Vim
    edD.keymap = vimD

    send(vimC, ['y', 'y'])
    send(vimD, ['p'])
    expect(edD.doc.text()).toBe('target\nfirst')
  })

  test('supports motions, operators, dot repeat, named registers, and undo/redo', () => {
    const ed = new Editor('one two three\nfour five', plain)
    const v = new Vim(ed)
    ed.keymap = v

    // Delete first word into register a, repeat with dot, then paste.
    send(v, ['"', 'a', 'd', 'w'])
    expect(ed.doc.lines[0]).toBe('two three')
    send(v, ['.'])
    expect(ed.doc.lines[0]).toBe('three')
    send(v, ['u'])
    expect(ed.doc.lines[0]).toBe('two three')
    send(v, ['C-r'])
    expect(ed.doc.lines[0]).toBe('three')
    send(v, ['"', 'a', 'P'])
    expect(ed.doc.lines[0]).toBe('two three')
  })

  test('keeps ./vim lazy and unloaded by eager entrypoints', () => {
    const eagerFiles = [
      '../entry.ts',
      '../CodeView.ts',
      '../DiffView.ts',
      '../languages.ts',
      '../html.ts',
      './editor.ts',
      './plain.ts',
      '../view/view.ts',
      '../react/CodeView.tsx',
    ]
    for (const rel of eagerFiles) {
      const src = readFileSync(resolve(import.meta.dirname, rel), 'utf8')
      expect(src, `${rel} must not statically import vim`).not.toMatch(/from\s+['"][^'"]*vim(?:\.js)?['"]/)
      expect(src, `${rel} must not side-effect import vim`).not.toMatch(/import\s+['"][^'"]*vim(?:\.js)?['"]/)
    }
  })

  test('ex substitute handles escaped slashes, ranges, flags, and adversarial inputs in linear time', () => {
    const ed = new Editor('a/b a/b\nfoo\\bar\nkeep', plain)
    const v = new Vim(ed)
    ed.keymap = v

    const runEx = (cmd: string) => {
      send(v, [':', ...cmd, 'Enter'])
    }

    // Substitute with escaped slashes and global flag.
    runEx('s/a\\/b/x\\/y/g')
    expect(ed.doc.lines[0]).toBe('x/y x/y')

    // Substitute with escaped backslash before the delimiter on a line range.
    runEx('2,2s/foo\\\\/baz/')
    expect(ed.doc.lines[1]).toBe('bazbar')

    // Adversarial inputs that triggered exponential backtracking finish quickly in linear time.
    const repeat = '\\.'.repeat(2_000)
    let exMs = 0
    for (const cmd of [`s/${repeat}`, `s//${repeat}/x`]) {
      send(v, [':', ...cmd])
      const t0 = performance.now()
      send(v, ['Enter'])
      exMs += performance.now() - t0
    }
    expect(exMs).toBeLessThan(50)
    expect(ed.doc.lines[2]).toBe('keep')
  })
})
