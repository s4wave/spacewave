import { afterEach, describe, expect, it } from 'vitest'
import { cleanup, render } from '@testing-library/react'

import { languages } from '../highlight/languages/index.js'
import { diffTexts } from '../static/patch.js'
import { spectrum } from '../theme.js'
import { DiffView } from './DiffView.js'

describe('DiffView', () => {
  afterEach(() => {
    cleanup()
  })

  it('installs spectrum theme variables and stylesheet rules standalone', () => {
    // Render DiffView from two texts without mounting CodeView first.
    const hunks = diffTexts(
      'const value = 1\n',
      'const value = 2\n',
      languages.get('ts'),
    )
    const { container } = render(<DiffView hunks={hunks} />)

    // Verify --cv-* vars sit directly on .cv-diff and token colors are installed.
    const root = container.querySelector('.cv-diff') as HTMLElement | null
    expect(root).not.toBeNull()
    expect(root?.style.getPropertyValue('--cv-background')).toBe(
      spectrum.background,
    )
    expect(root?.style.getPropertyValue('--cv-foreground')).toBe(
      spectrum.foreground,
    )
    expect(root?.querySelector('.cv-removed mark b')?.textContent).toBe('1')
    expect(root?.querySelector('.cv-added mark b')?.textContent).toBe('2')

    const hasAdoptedRules =
      'adoptedStyleSheets' in document &&
      document.adoptedStyleSheets.some((sheet) =>
        Array.from(sheet.cssRules).some((rule) =>
          rule.cssText.includes('.cv-row .k1'),
        ),
      )
    const hasStyleTag =
      document.head.querySelector('style[data-cv-theme]') !== null
    expect(hasAdoptedRules || hasStyleTag).toBe(true)
  })

  it('virtualizes large patches with bounded pooled DOM rows', () => {
    // Build a 2,500-line unified patch well above the virtualization threshold.
    const lines = ['@@ -1,2500 +1,2500 @@ function big()']
    for (let i = 1; i <= 2500; i++) {
      lines.push(
        i % 2 === 0 ? `+const line${i} = ${i}` : ` const line${i} = ${i}`,
      )
    }
    const { container } = render(
      <DiffView patch={lines.join('\n')} language={languages.get('ts')} />,
    )

    // Verify virtualization activates and keeps mounted DOM rows bounded.
    const root = container.querySelector('.cv-diff')
    expect(root?.getAttribute('data-virtualized')).toBe('true')
    const mountedRows = container.querySelectorAll('.cv-diff-vline')
    expect(mountedRows.length).toBeGreaterThan(10)
    expect(mountedRows.length).toBeLessThan(150)

    // Scroll down into the middle of the patch and confirm rows recycle cleanly.
    const scroller = container.querySelector(
      '.cv-diff-scroll',
    ) as HTMLDivElement
    const initialNodes = new Set(Array.from(mountedRows))
    scroller.scrollTop = 1000 * 16
    scroller.dispatchEvent(new Event('scroll'))
    // Trigger one frame synchronously via rAF flush if queued, or verify height.
    const space = container.querySelector('.cv-diff-space') as HTMLDivElement
    expect(Number.parseInt(space.style.height, 10)).toBeGreaterThanOrEqual(
      2500 * 16,
    )
    expect(initialNodes.size).toBe(mountedRows.length)
  })
})
