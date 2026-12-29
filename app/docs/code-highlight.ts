import { codeFenceKey, type CodeFence } from './code-fence.js'
import highlights from './code-highlight.generated.json'

// highlightedHtml maps each docs code fence to its build-time codeHtml output.
// Regenerate with `bun run gen:docs-code` after editing docs code fences.
const highlightedHtml = new Map(
  highlights.map((fence) => [codeFenceKey(fence), fence.html]),
)

// getHighlightedHtml returns the prerendered HTML for a docs code fence.
export function getHighlightedHtml(fence: CodeFence): string | undefined {
  return highlightedHtml.get(codeFenceKey(fence))
}
