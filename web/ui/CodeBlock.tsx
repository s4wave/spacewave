// Adapted from Beautiful UI's CodeBlock
// (https://www.beautifului.dev/#code-block).
// Copyright (c) 2026 Shane Levine. Licensed under the MIT License; the full
// license text is in ATTRIBUTION.md.
// SPDX-License-Identifier: MIT
import type { ReactNode } from 'react'

import { cn } from '@s4wave/web/style/utils.js'

import { CopyButton } from '@s4wave/web/ui/CopyButton.js'

import { listingLines } from './code-listing.js'

/**
 * DiffLine is one line of a file's change: added, removed, or context. at is
 * its line number on its own side, the old file for a removed line and the
 * new file otherwise, so tone and at name the line within its change.
 */
export type DiffLine = { at: number; text: string; tone: 'add' | 'del' | 'ctx' }

// mono sets code and data: the mono face without ligatures, so "--" and "=>"
// read as typed.
const mono = 'font-mono [font-variant-ligatures:none]'

// NUMBERED_MAX is the most lines a listing draws one row per line for. A
// longer text renders as one block, so a tool's 50,000 line output costs
// one text node rather than a row per line.
const NUMBERED_MAX = 400

// body is the scrolling text area: it wraps inside the pane and scrolls on
// its own past a few dozen lines, never pushing the pane wide.
const body =
  'bg-background-deep m-0 max-h-80 min-w-0 overflow-auto overscroll-contain rounded-md py-2 text-xs leading-[1.65] [overflow-wrap:anywhere] [tab-size:2]'

/**
 * CodeBlock is a labelled block of code or output: a header with its title,
 * its line count and Copy, then the text with line numbers. Given diff, it
 * shows the change instead, each line numbered on its own side and tinted
 * by whether it was added or removed, with the change's size in the header.
 *
 * syntax colors keywords, strings and calls, for source; leave it off for
 * output. muted dims the text, for a block that repeats what is above it.
 * children replace the numbered listing for a caller that renders text in
 * its own frame, such as a grammar highlighter's output; the header still
 * counts and copies text.
 */
export function CodeBlock({
  title,
  icon,
  text,
  diff,
  syntax,
  muted,
  children,
}: {
  title: string
  icon?: ReactNode
  text: string
  diff?: DiffLine[]
  syntax?: boolean
  muted?: boolean
  children?: ReactNode
}) {
  return (
    <section aria-label={title} className="flex min-w-0 flex-col gap-0.5">
      <Header title={title} icon={icon} text={text} diff={diff} />
      {children ??
        (diff ? (
          <DiffBody diff={diff} syntax={syntax} />
        ) : (
          <Listing text={text} syntax={syntax} muted={muted} />
        ))}
    </section>
  )
}

// Header names the block, states its size and copies its text: a diff's
// lines added and removed, or a listing's line count.
function Header({
  title,
  icon,
  text,
  diff,
}: {
  title: string
  icon?: ReactNode
  text: string
  diff?: DiffLine[]
}) {
  const count = listingLines(text).length
  return (
    <div className="text-foreground-alt/62 flex min-h-5 items-center gap-1.5 text-xs select-none">
      {icon ? (
        <span aria-hidden className="grid place-items-center [&>svg]:size-3">
          {icon}
        </span>
      ) : null}
      <span className="text-foreground-alt min-w-0 truncate font-medium">
        {title}
      </span>
      {diff ? (
        <DiffStat diff={diff} />
      ) : count ? (
        <span className="shrink-0 tabular-nums">
          · {count === 1 ? '1 line' : `${count} lines`}
        </span>
      ) : null}
      <CopyButton text={text} label={`Copy ${title}`} className="ml-auto" />
    </div>
  )
}

// Listing is the text with numbered lines, or as one wrapped block once it
// runs past NUMBERED_MAX lines.
function Listing({
  text,
  syntax,
  muted,
}: {
  text: string
  syntax?: boolean
  muted?: boolean
}) {
  const lines = listingLines(text)
  const tone = muted ? 'text-foreground-alt/72' : 'text-foreground-alt'
  if (lines.length > NUMBERED_MAX) {
    return (
      <pre className={cn(body, mono, 'px-3 whitespace-pre-wrap', tone)}>
        {text}
      </pre>
    )
  }
  return (
    <div className={cn(body, mono, 'relative', tone)}>
      <Rail />
      {lines.map((line, i) => (
        <Row
          // A listing's lines never reorder; the number is the line.
          // oxlint-disable-next-line react-doctor/no-array-index-as-key
          key={i}
          n={i + 1}
        >
          {syntax ? highlight(line) : line}
        </Row>
      ))}
    </div>
  )
}

// DiffStat is a change's size in the header: lines added and removed.
function DiffStat({ diff }: { diff: DiffLine[] }) {
  const added = diff.filter((l) => l.tone === 'add').length
  const removed = diff.filter((l) => l.tone === 'del').length
  return (
    <span className="flex shrink-0 gap-1.5 font-mono tabular-nums">
      <span className="text-success">+{added}</span>
      <span className="text-error">−{removed}</span>
    </span>
  )
}

// DiffBody is a change line by line: each numbered on its own side, an
// accent bar and tint on added and removed lines.
function DiffBody({ diff, syntax }: { diff: DiffLine[]; syntax?: boolean }) {
  return (
    <div className={cn(body, mono, 'text-foreground-alt relative')}>
      <Rail />
      {diff.map((line) => (
        <Row
          key={`${line.tone}${line.at}`}
          n={line.at}
          tone={line.tone}
          className={cn(
            line.tone === 'add' && 'bg-success/10',
            line.tone === 'del' && 'bg-error-bg',
          )}
        >
          {syntax ? highlight(line.text) : line.text}
        </Row>
      ))}
    </div>
  )
}

// Rail is the hairline between the line numbers and the text.
function Rail() {
  return (
    <span
      aria-hidden
      className="bg-foreground/10 pointer-events-none absolute inset-y-0 left-8 w-px"
    />
  )
}

// Row is one line: its number in the gutter, then its text, wrapping under
// itself. An added or removed line carries a bar at its left edge.
function Row({
  n,
  tone,
  className,
  children,
}: {
  n: number
  tone?: DiffLine['tone']
  className?: string
  children: ReactNode
}) {
  return (
    <div
      className={cn(
        'relative grid grid-cols-[2rem_minmax(0,1fr)] items-start',
        className,
      )}
    >
      {tone === 'add' || tone === 'del' ? (
        <span
          aria-hidden
          className={cn(
            'absolute inset-y-0 left-0 w-[3px]',
            tone === 'add' ? 'bg-success' : 'bg-error',
          )}
        />
      ) : null}
      <span
        aria-hidden
        className={cn(
          'text-center tabular-nums select-none',
          tone === 'add' && 'text-success',
          tone === 'del' && 'text-error',
          tone !== 'add' && tone !== 'del' && 'text-foreground-alt/62',
        )}
      >
        {n}
      </span>
      <code className="pr-3 pl-2 whitespace-pre-wrap">{children}</code>
    </div>
  )
}

// keywords are the words the highlighter colors as keywords, from
// JavaScript and Python, the languages agent sessions run.
const keywords = [
  'import',
  'from',
  'export',
  'default',
  'async',
  'function',
  'const',
  'let',
  'var',
  'await',
  'return',
  'if',
  'else',
  'for',
  'while',
  'new',
  'throw',
  'try',
  'catch',
  'null',
  'true',
  'false',
  'undefined',
  'def',
  'class',
  'in',
  'not',
  'and',
  'or',
  'None',
  'True',
  'False',
]
const keywordSet = new Set(keywords)

// token matches what the highlighter colors: a quoted string, a number, a
// keyword, or a name followed by a call's open parenthesis. Keywords come
// before names, so "if (" reads as a keyword.
const token = new RegExp(
  [
    String.raw`"(?:\\.|[^"\\])*"`,
    String.raw`'(?:\\.|[^'\\])*'`,
    '`[^`]*`',
    String.raw`\b\d+(?:\.\d+)?\b`,
    `\\b(?:${keywords.join('|')})\\b`,
    String.raw`[A-Za-z_$][\w$]*(?=\s*\()`,
  ].join('|'),
  'g',
)

// highlight colors one line of source: strings and numbers warm, keywords
// in the brand color, calls in the text color at medium weight.
function highlight(text: string): ReactNode[] {
  // Walk the matches, keeping the plain text between them as it is.
  const nodes: ReactNode[] = []
  let last = 0
  for (const m of text.matchAll(token)) {
    const at = m.index ?? 0
    const t = m[0]
    if (at > last) nodes.push(text.slice(last, at))
    const tone = /^["'`\d]/.test(t)
      ? 'text-warning'
      : keywordSet.has(t)
        ? 'text-brand'
        : 'text-foreground font-medium'
    nodes.push(
      <span key={at} className={tone}>
        {t}
      </span>,
    )
    last = at + t.length
  }
  if (last < text.length) nodes.push(text.slice(last))
  return nodes
}
