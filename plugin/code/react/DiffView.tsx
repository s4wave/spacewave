import { useMemo } from 'react'

import type { Language } from '../highlight/language.js'
import { parsePatch, type PatchLine } from '../static/patch.js'
import { spectrum, type Theme } from '../theme.js'
import '../view/view.css'
import { html } from '../view/dom-painter.js'

const signs = { same: ' ', removed: '-', added: '+' }

/** DiffView shows one file's unified patch in the code view's type and colors. */
export function DiffView({ patch, language, theme = spectrum }: { patch: string; language: Language; theme?: Theme }) {
  const hunks = useMemo(() => parsePatch(patch, language), [patch, language])
  return (
    // oxlint-disable-next-line shadcn/no-unknown-classes
    <div className="cv-diff">
      {hunks.map((hunk) => {
        const firstLine = hunk.lines[0]
        const hunkKey = `${firstLine?.before ?? 'x'}-${firstLine?.after ?? 'x'}-${hunk.title}`
        return (
        <section key={hunkKey}>
          <header>{hunk.title}</header>
          {hunk.lines.map((line) => (
            <div key={`${line.kind}-${line.before ?? 'x'}-${line.after ?? 'x'}`} className={`cv-${line.kind}`}>
              <span>{line.after ?? line.before}</span>
              <span>{signs[line.kind]}</span>
              <Code line={line} depths={theme.depths} />
            </div>
          ))}
        </section>
        )
      })}
    </div>
  )
}

function Code({ line, depths }: { line: PatchLine; depths: string[] }) {
  const { changed, text } = line
  return (
    // oxlint-disable-next-line shadcn/no-unknown-classes
    <code className="cv-row">
      {changed && changed[1] > changed[0] ? <mark aria-hidden>{text.slice(0, changed[0])}<b>{text.slice(...changed)}</b></mark> : null}
      <span dangerouslySetInnerHTML={{ __html: html({ line: 0, text, tokens: line.tokens, depth: 0, marks: [] }, depths) }} />
    </code>
  )
}
