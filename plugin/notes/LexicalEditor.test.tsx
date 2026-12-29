import { act, cleanup, render, screen } from '@testing-library/react'
import { $isCodeHighlightNode, $isCodeNode } from '@lexical/code-core'
import { TOGGLE_LINK_COMMAND } from '@lexical/link'
import {
  $createLineBreakNode,
  $createParagraphNode,
  $createRangeSelection,
  $createTabNode,
  $getRoot,
  $getSelection,
  $isLineBreakNode,
  $isRangeSelection,
  $isTextNode,
  $selectAll,
  $setSelection,
  type LexicalEditor as Editor,
  type PointType,
} from 'lexical'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { spectrum } from '@s4wave/code/html.js'
import { Kind } from '@s4wave/code/languages.js'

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

// renderMarkdownCode mounts a markdown note and reads the highlighted code nodes synchronously.
function renderMarkdownCode(markdown: string): {
  root: HTMLElement
  editor: Editor
  codeEl: HTMLElement | null
  tokenStyles: string[]
} {
  render(
    <LexicalEditor content={markdown} format="markdown" onSave={vi.fn()} />,
  )
  const root = screen.getByLabelText('Note editor')
  const editor: Editor = Reflect.get(root, '__lexicalEditor')
  const tokenStyles: string[] = []
  editor.getEditorState().read(() => {
    for (const child of $getRoot().getChildren()) {
      if (!$isCodeNode(child)) continue
      for (const token of child.getChildren()) {
        if ($isCodeHighlightNode(token)) {
          tokenStyles.push(token.getStyle())
        }
      }
    }
  })
  return {
    root,
    editor,
    codeEl: root.querySelector('code.cv-code'),
    tokenStyles,
  }
}

// readCodePointOffset calculates the character offset of a Lexical point inside the first CodeNode.
function readCodePointOffset(
  codeNode: ReturnType<typeof $getRoot>['getFirstChild'] extends () => infer R
    ? NonNullable<R>
    : never,
  point: PointType,
): number {
  if (!$isCodeNode(codeNode)) {
    throw new Error('Expected CodeNode')
  }
  const pointNode = point.getNode()
  if (pointNode === codeNode && point.type === 'element') {
    return codeNode
      .getChildren()
      .slice(0, point.offset)
      .reduce((sum, child) => sum + child.getTextContentSize(), 0)
  }
  return (
    point.offset +
    pointNode
      .getPreviousSiblings()
      .reduce((sum, sibling) => sum + sibling.getTextContentSize(), 0)
  )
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

  it('highlights code blocks synchronously in the spectrum palette across languages', () => {
    const cases = [
      {
        lang: 'ts',
        snippet: 'const msg = "hi"',
        expectedColors: [
          spectrum.styles[Kind.Keyword]?.color,
          spectrum.styles[Kind.String]?.color,
        ],
      },
      {
        lang: 'go',
        snippet: 'func main() {\n\treturn 42\n}',
        expectedColors: [
          spectrum.styles[Kind.Keyword]?.color,
          spectrum.styles[Kind.Number]?.color,
        ],
      },
      {
        lang: 'rust',
        snippet: 'fn greet() -> &str { "ok" }',
        expectedColors: [
          spectrum.styles[Kind.Keyword]?.color,
          spectrum.styles[Kind.String]?.color,
        ],
      },
      {
        lang: 'blood',
        snippet: 'fn main() -> i32 { 1 }',
        expectedColors: [
          spectrum.styles[Kind.Keyword]?.color,
          spectrum.styles[Kind.Number]?.color,
        ],
      },
      {
        lang: 'json',
        snippet: '{"count": 7, "ok": true}',
        expectedColors: [
          spectrum.styles[Kind.Property]?.color,
          spectrum.styles[Kind.Number]?.color,
        ],
      },
    ]

    for (const { lang, snippet, expectedColors } of cases) {
      // Mount each fenced block and assert spectrum styles synchronously.
      const markdown = `\`\`\`${lang}\n${snippet}\n\`\`\``
      const { codeEl, tokenStyles } = renderMarkdownCode(markdown)

      expect(codeEl).not.toBeNull()
      expect(codeEl?.className).toContain('cv-code')
      expect(codeEl?.className).toContain('font-mono')
      expect(codeEl?.getAttribute('data-theme')).toBe('spectrum')
      expect(codeEl?.getAttribute('data-highlight-language')).toBe(lang)
      for (const color of expectedColors) {
        expect(color).toBeDefined()
        expect(tokenStyles.some((style) => style.includes(color!))).toBe(true)
      }
      cleanup()
    }
  })

  it('falls back to plain code highlighting without altering non-code prose styling', () => {
    // Render prose with inline code alongside untagged and unknown fenced blocks.
    const markdown = [
      'Plain paragraph with `inline` code.',
      '',
      '```unknownlang',
      'hello\tworld',
      '```',
      '',
      '```',
      'untagged block',
      '```',
    ].join('\n')
    const { root, tokenStyles } = renderMarkdownCode(markdown)

    // Verify both fallback blocks render in the spectrum frame without syntax colors.
    const codeBlocks = root.querySelectorAll('code.cv-code')
    expect(codeBlocks).toHaveLength(2)
    expect(codeBlocks[0].getAttribute('data-highlight-language')).toBeNull()
    expect(codeBlocks[1].getAttribute('data-language')).toBeNull()
    expect(codeBlocks[1].getAttribute('data-highlight-language')).toBeNull()
    expect(tokenStyles.every((style) => style === '')).toBe(true)

    // Verify surrounding paragraph and inline code keep their non-code prose classes.
    const paragraph = root.querySelector('p')
    expect(paragraph).not.toBeNull()
    expect(paragraph?.className).not.toContain('cv-code')
    expect(paragraph?.getAttribute('style')).toBeNull()
    const inlineCode = paragraph?.querySelector('code')
    const inlineCodeSpan = inlineCode?.querySelector('span') ?? inlineCode
    expect(inlineCodeSpan?.className).toContain('bg-muted')
    expect(inlineCode?.className).not.toContain('cv-code')
  })

  it('converts CodeHighlightNode back to plain TextNode when unwrapped from a CodeNode', () => {
    // Move highlighted code children into a paragraph and confirm plain TextNodes remain.
    const { editor } = renderMarkdownCode('```ts\nconst x = 1\n```')
    editor.update(
      () => {
        const rootNode = $getRoot()
        const codeNode = rootNode.getFirstChild()
        expect($isCodeNode(codeNode)).toBe(true)
        if (!$isCodeNode(codeNode)) return
        const paragraph = $createParagraphNode()
        for (const child of codeNode.getChildren()) {
          paragraph.append(child)
        }
        codeNode.replace(paragraph)
      },
      { discrete: true },
    )

    editor.getEditorState().read(() => {
      const paragraph = $getRoot().getFirstChild()
      expect(paragraph?.getType()).toBe('paragraph')
      const children =
        paragraph && 'getChildren' in paragraph
          ? (paragraph as ReturnType<typeof $createParagraphNode>).getChildren()
          : []
      expect(children.length).toBeGreaterThan(0)
      for (const child of children) {
        expect($isCodeHighlightNode(child)).toBe(false)
        expect($isTextNode(child)).toBe(true)
      }
    })
  })

  it('keeps caret on empty line 2 when changing language from plain to ts', () => {
    // Create a plain code block with a trailing empty line and place the caret on line 2.
    const { editor } = renderMarkdownCode('```plain\nconst msg = "hi"\n```')
    editor.update(
      () => {
        const codeNode = $getRoot().getFirstChild()
        expect($isCodeNode(codeNode)).toBe(true)
        if (!$isCodeNode(codeNode)) return
        codeNode.append($createLineBreakNode())
        const endIndex = codeNode.getChildrenSize()
        codeNode.select(endIndex, endIndex)
      },
      { discrete: true },
    )

    // Switch language to TypeScript so line 1 splits into multiple highlight tokens.
    editor.update(
      () => {
        const codeNode = $getRoot().getFirstChild()
        if (!$isCodeNode(codeNode)) return
        codeNode.setLanguage('ts')
      },
      { discrete: true },
    )

    // Confirm the caret stays on line 2 after the line break instead of jumping into line 1.
    editor.getEditorState().read(() => {
      const codeNode = $getRoot().getFirstChild()
      expect($isCodeNode(codeNode)).toBe(true)
      if (!$isCodeNode(codeNode)) return
      const selection = $getSelection()
      expect($isRangeSelection(selection)).toBe(true)
      if (!$isRangeSelection(selection)) return

      const expectedOffset = codeNode.getTextContentSize()
      expect(selection.isCollapsed()).toBe(true)
      expect(readCodePointOffset(codeNode, selection.anchor)).toBe(
        expectedOffset,
      )
      expect(selection.anchor.type).toBe('element')
      expect(selection.anchor.offset).toBe(codeNode.getChildrenSize())
      expect($isLineBreakNode(codeNode.getLastChild())).toBe(true)
    })
  })

  it('preserves non-collapsed range selection across language change', () => {
    // Select the range spanning "msg = \"hi\"" in a plain code block, then switch to ts.
    const { editor } = renderMarkdownCode('```plain\nconst msg = "hi"\n```')
    editor.update(
      () => {
        const codeNode = $getRoot().getFirstChild()
        if (!$isCodeNode(codeNode)) return
        const textNode = codeNode.getFirstChild()
        if (!$isTextNode(textNode)) return
        const range = $createRangeSelection()
        range.anchor.set(textNode.getKey(), 6, 'text')
        range.focus.set(textNode.getKey(), 16, 'text')
        $setSelection(range)
        codeNode.setLanguage('ts')
      },
      { discrete: true },
    )

    // Verify both anchor and focus survive re-tokenization without collapsing.
    editor.getEditorState().read(() => {
      const codeNode = $getRoot().getFirstChild()
      if (!$isCodeNode(codeNode)) return
      const selection = $getSelection()
      expect($isRangeSelection(selection)).toBe(true)
      if (!$isRangeSelection(selection)) return

      expect(selection.isCollapsed()).toBe(false)
      expect(readCodePointOffset(codeNode, selection.anchor)).toBe(6)
      expect(readCodePointOffset(codeNode, selection.focus)).toBe(16)
      expect(selection.getTextContent()).toBe('msg = "hi"')
    })
  })

  it('keeps caret aligned during mid-line typing, newline, tab insertion, and backspace across token boundaries', () => {
    // Start with a TypeScript block and exercise edits that split and merge tokens.
    const { editor } = renderMarkdownCode('```ts\nconst x = 1\n```')

    // Delete the "t" in "const" so the keyword token merges with plain text.
    editor.update(
      () => {
        const codeNode = $getRoot().getFirstChild()
        if (!$isCodeNode(codeNode)) return
        const kw = codeNode.getFirstChild()
        if (!$isTextNode(kw)) return
        const selection = kw.select(4, 5)
        selection.removeText()
      },
      { discrete: true },
    )
    editor.getEditorState().read(() => {
      const codeNode = $getRoot().getFirstChild()
      if (!$isCodeNode(codeNode)) return
      const selection = $getSelection()
      expect(codeNode.getTextContent()).toBe('cons x = 1')
      expect($isRangeSelection(selection)).toBe(true)
      if ($isRangeSelection(selection)) {
        expect(readCodePointOffset(codeNode, selection.anchor)).toBe(4)
      }
    })

    // Re-type "t" to restore the keyword token, then insert a newline and a tab.
    editor.update(
      () => {
        const selection = $getSelection()
        if ($isRangeSelection(selection)) {
          selection.insertText('t')
        }
      },
      { discrete: true },
    )
    editor.update(
      () => {
        const codeNode = $getRoot().getFirstChild()
        if (!$isCodeNode(codeNode)) return
        const end = codeNode.getChildrenSize()
        codeNode.select(end, end)
        const selection = $getSelection()
        if ($isRangeSelection(selection)) {
          selection.insertNodes([$createLineBreakNode(), $createTabNode()])
          selection.insertText('return x')
        }
      },
      { discrete: true },
    )

    // Verify full code text, tab preservation, keyword coloring, and final caret offset.
    editor.getEditorState().read(() => {
      const codeNode = $getRoot().getFirstChild()
      if (!$isCodeNode(codeNode)) return
      const selection = $getSelection()
      expect(codeNode.getTextContent()).toBe('const x = 1\n\treturn x')
      expect($isRangeSelection(selection)).toBe(true)
      if ($isRangeSelection(selection)) {
        expect(readCodePointOffset(codeNode, selection.anchor)).toBe(
          'const x = 1\n\treturn x'.length,
        )
      }
      const styles = codeNode
        .getChildren()
        .filter($isCodeHighlightNode)
        .map((n) => n.getStyle())
      expect(
        styles.some((s) => s.includes(spectrum.styles[Kind.Keyword]!.color)),
      ).toBe(true)
    })
  })
})
