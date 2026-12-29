import type { HTMLAttributes } from 'react'

import { CodeBlock } from '@s4wave/web/ui/CodeBlock.js'

import { readCodeFence } from './code-fence.js'
import { getHighlightedHtml } from './code-highlight.js'

/**
 * PreBlock is the markdown-to-jsx override for <pre> elements. A fenced code
 * block renders as a CodeBlock titled with its language, around the
 * highlighting prerendered at build time; a fence missing from the generated
 * table renders as plain text, and a <pre> without a language stays as it is.
 */
export function PreBlock({
  children,
  ...props
}: HTMLAttributes<HTMLPreElement>) {
  // Only a language-tagged fence becomes a CodeBlock.
  const fence = readCodeFence(children)
  if (!fence) return <pre {...props}>{children}</pre>

  // The generated table holds the fence's highlighted HTML when it was built.
  const html = getHighlightedHtml(fence)
  return (
    <div data-docs-code>
      <CodeBlock title={fence.lang} text={fence.code}>
        {html ? (
          <div dangerouslySetInnerHTML={{ __html: html }} />
        ) : (
          <pre>
            <code>{fence.code}</code>
          </pre>
        )}
      </CodeBlock>
    </div>
  )
}
