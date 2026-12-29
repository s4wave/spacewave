import { describe, expect, it } from 'vitest'

import { spectrum } from '../../plugin/code/html.js'
import { highlightCodeBlocks } from './highlight-code-blocks.js'

describe('highlightCodeBlocks', () => {
  it('highlights fenced code synchronously in the spectrum palette', () => {
    // Include a blank line inside the fence so HTML block safety is covered.
    const markdown = [
      'Intro paragraph.',
      '',
      '```ts',
      'const a = 1',
      '',
      'export const b = "ok"',
      '```',
      '',
      'Outro paragraph.',
    ].join('\n')

    const result = highlightCodeBlocks(markdown)

    // Verify spectrum colors, cv-code class, and zero raw blank lines inside <pre>.
    expect(result).toContain('class="cv-code"')
    expect(result).toContain(`background-color:${spectrum.background}`)
    expect(result).toContain('#5ad4e6')
    expect(result).toContain('#fce566')
    const preMatch = result.match(/<pre[\s\S]*?<\/pre>/)
    expect(preMatch).not.toBeNull()
    expect(preMatch?.[0]).not.toContain('\n\n')
    expect(result).toContain('Intro paragraph.')
    expect(result).toContain('Outro paragraph.')
  })

  it('falls back cleanly for unknown or omitted fence languages', () => {
    const result = highlightCodeBlocks('```\n<tag>&</tag>\n```')
    expect(result).toContain('class="cv-code"')
    expect(result).toContain('&lt;tag&gt;&amp;&lt;/tag&gt;')
  })
})
