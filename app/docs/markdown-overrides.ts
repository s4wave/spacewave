import { PreBlock } from './CodeBlock.js'
import { DocsTable } from './DocsTable.js'
import { MarkdownLink } from './MarkdownLink.js'

// docsMarkdownOverrides is the shared markdown-to-jsx configuration for every
// docs surface: internal-link handling, syntax-highlighted code blocks, and
// overflow-safe tables. Both the docs site and the in-app documentation viewer
// render markdown through this one configuration so their prose behaves
// identically.
export const docsMarkdownOverrides = {
  overrides: {
    a: { component: MarkdownLink },
    pre: { component: PreBlock },
    table: { component: DocsTable },
  },
}
