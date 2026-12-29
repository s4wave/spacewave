import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render } from '@testing-library/react'

import { CodeBlock } from './CodeBlock.js'
import { spectrum } from './theme.js'

describe('CodeBlock', () => {
  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
  })

  it('renders syntax highlighting synchronously in the spectrum palette', () => {
    // Render a TypeScript snippet and inspect the DOM immediately without awaiting.
    const { container } = render(
      <CodeBlock code={'const msg = "hi"'} language="ts" />,
    )

    const pre = container.querySelector('pre.cv-code')
    expect(pre).not.toBeNull()
    expect(pre?.getAttribute('style')).toContain(
      `background-color:${spectrum.background}`,
    )
    expect(pre?.getAttribute('style')).toContain(`color:${spectrum.foreground}`)
    expect(pre?.innerHTML).toContain('#5ad4e6')
    expect(pre?.innerHTML).toContain('#fce566')
    expect(pre?.textContent).toBe('const msg = "hi"')
  })

  it('escapes unknown languages as plain text and copies raw code', () => {
    // Stub clipboard writeText and verify plain escaped rendering plus copy.
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    })

    const code = '<b>plain & safe</b>'
    const { container, getByTitle } = render(
      <CodeBlock code={code} language="unknown-lang" />,
    )

    const pre = container.querySelector('pre.cv-code')
    expect(pre?.textContent).toBe(code)
    expect(pre?.querySelector('b')).toBeNull()

    fireEvent.click(getByTitle('Copy code'))
    expect(writeText).toHaveBeenCalledWith(code)
  })
})
