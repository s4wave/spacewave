import type { Language } from '../highlight/language.js'
import { Kind } from '../highlight/kind.js'
import { tokenize } from '../highlight/lines.js'
import { spectrum, type Theme } from '../theme.js'
import { html } from '../view/dom-painter.js'

const escapes: Record<string, string> = {
  '&': '&amp;',
  '<': '&lt;',
  '>': '&gt;',
}

const attrEscapes: Record<string, string> = {
  ...escapes,
  '"': '&quot;',
  "'": '&#39;',
}

// escapeAttr escapes HTML characters and quotes for inline attribute values.
function escapeAttr(value: string): string {
  return /[&<>"']/.test(value)
    ? value.replace(/[&<>"']/g, (c) => attrEscapes[c])
    : value
}

/** codeHtml renders code as the inside of a <pre>. It needs no DOM, so a build script can call it. */
export function codeHtml(
  code: string,
  language: Language,
  depths: string[],
): string {
  let depth = 0
  return tokenize(code.split(/\r?\n/), language)
    .map((line) => {
      const out = html({ line: 0, ...line, depth, marks: [] }, depths)
      for (let i = 1; i < line.tokens.length; i += 2) {
        if (line.tokens[i] === Kind.Open) depth++
        else if (line.tokens[i] === Kind.Close) depth = Math.max(0, depth - 1)
      }
      return out
    })
    .join('\n')
}

/**
 * codeBlockHtml renders code as a self-contained <pre class="cv-code"> block
 * colored directly from theme (spectrum by default). Each line wraps in a
 * span so blank lines never break HTML blocks inside Markdown parsers.
 */
export function codeBlockHtml(
  code: string,
  language: Language,
  theme: Theme = spectrum,
): string {
  // Tokenize each line and emit inline token colors directly from the theme.
  let depth = 0
  const lines = tokenize(code.split(/\r?\n/), language).map((line) => {
    let out = ''
    let from = 0
    for (let i = 0; i < line.tokens.length; i += 2) {
      const end = line.tokens[i]
      const kind = line.tokens[i + 1]
      const raw = line.text.slice(from, end)
      const safe = /[&<>]/.test(raw)
        ? raw.replace(/[&<>]/g, (c) => escapes[c])
        : raw
      if (kind === Kind.Open || kind === Kind.Close) {
        if (kind === Kind.Close) depth = Math.max(0, depth - 1)
        const color = theme.depths[depth % theme.depths.length]
        out += color
          ? `<span style="color:${escapeAttr(color)}">${safe}</span>`
          : safe
        if (kind === Kind.Open) depth++
      } else if (kind === Kind.Text) {
        out += safe
      } else {
        const style = theme.styles[kind as Kind]
        const css = style
          ? `color:${style.color}${style.bold ? ';font-weight:700' : ''}`
          : ''
        out += css ? `<span style="${escapeAttr(css)}">${safe}</span>` : safe
      }
      from = end
    }
    return `<span class="cv-code-line">${out}</span>`
  })

  // Wrap lines in a scrollable cv-code frame with the theme surface colors.
  return `<pre class="cv-code" style="background-color:${escapeAttr(theme.background)};color:${escapeAttr(theme.foreground)}" tabindex="0"><code>${lines.join('\n')}</code></pre>`
}
