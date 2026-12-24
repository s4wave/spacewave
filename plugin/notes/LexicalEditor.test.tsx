import { act, cleanup, render, screen } from '@testing-library/react'
import { $selectAll, type LexicalEditor as Editor } from 'lexical'
import { TOGGLE_LINK_COMMAND } from '@lexical/link'
import { afterEach, describe, expect, it, vi } from 'vitest'

vi.mock('@s4wave/web/command/useCommand.js', () => ({ useCommand: vi.fn() }))

import LexicalEditor from './LexicalEditor.js'

// linkSelection opens content in the editor, links all of it to url and
// returns the address of the link, or null when the editor made none.
async function linkSelection(url: string): Promise<string | null> {
  render(<LexicalEditor content="text" format="markdown" onSave={vi.fn()} />)
  const root = screen.getByLabelText('Note editor')
  const editor: Editor = Reflect.get(root, '__lexicalEditor')
  await act(async () => {
    editor.update(() => void $selectAll(), { discrete: true })
    editor.dispatchCommand(TOGGLE_LINK_COMMAND, url)
    await Promise.resolve()
  })
  const href = root.querySelector('a')?.getAttribute('href') ?? null
  cleanup()
  return href
}

describe('LexicalEditor', () => {
  afterEach(cleanup)

  it('links text to a safe URL', async () => {
    expect(await linkSelection('https://example.com/a')).toBe(
      'https://example.com/a',
    )
    expect(await linkSelection('mailto:hi@example.com')).toBe(
      'mailto:hi@example.com',
    )
  })

  it('refuses to link text to an unsafe URL', async () => {
    for (const url of [
      'javascript:alert(1)',
      'java\tscript:alert(1)',
      '\u00a0\x01javascript:alert(1)',
      'data:image/svg+xml,<svg/>',
      'vbscript:msgbox(1)',
      'file:///etc/passwd',
      'smb://host/share',
      '//evil.example/path',
      '',
    ]) {
      expect(await linkSelection(url)).toBeNull()
    }
  })
})
