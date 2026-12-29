import { codeBlockHtml, spectrum } from '../../plugin/code/html.js'
import { languages } from '../../plugin/code/languages.js'

/**
 * highlightCodeBlocks highlights fenced markdown code blocks synchronously
 * using codeBlockHtml in the spectrum palette.
 */
export function highlightCodeBlocks(content: string): string {
  const codeBlockRegex = /```([\w+-]+)?\n([\s\S]*?)```/g
  return content.replace(
    codeBlockRegex,
    (_match: string, lang: string | undefined, code: string) => {
      const language = lang || 'text'
      const trimmedCode = code.replace(/\n$/, '')
      const highlighted = codeBlockHtml(
        trimmedCode,
        languages.get(language),
        spectrum,
      )
      return `<div>${highlighted}</div>`
    },
  )
}
