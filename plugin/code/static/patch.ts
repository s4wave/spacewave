import type { Language } from '../highlight/language.js'
import { tokenize, type Line } from '../highlight/lines.js'

/** PatchLine is one drawn line of a patch. */
export interface PatchLine extends Line {
  kind: 'same' | 'removed' | 'added'
  before: number | null
  after: number | null
  /** changed is the range that differs from the line this one replaces. */
  changed: [from: number, to: number] | null
}

/** Hunk is one run of changed lines and the lines around them. */
export interface Hunk {
  /** title is what follows the second @@, such as the enclosing function. */
  title: string
  lines: PatchLine[]
}

const header = /^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@ ?(.*)$/

/**
 * parsePatch reads one file's unified diff. It highlights each side by itself,
 * so a removed line cannot open a string that swallows the line after it.
 */
export function parsePatch(patch: string, language: Language): Hunk[] {
  const source = patch.split(/\r?\n/)
  const hunks: Hunk[] = []
  for (let i = 0; i < source.length; i++) {
    const match = header.exec(source[i])
    if (!match) continue
    let before = Number(match[1])
    let after = Number(match[3])
    // The counts, not the text, end a hunk: a removed line may read "-- x".
    let olds = Number(match[2] ?? 1)
    let news = Number(match[4] ?? 1)
    const lines: PatchLine[] = []
    while ((olds > 0 || news > 0) && i + 1 < source.length) {
      const raw = source[++i]
      const text = raw.slice(1)
      if (raw[0] === '\\') continue
      const kind = raw[0] === '-' ? 'removed' : raw[0] === '+' ? 'added' : 'same'
      if (kind !== 'added') olds--
      if (kind !== 'removed') news--
      lines.push({ kind, text, tokens: [], changed: null, before: kind === 'added' ? null : before++, after: kind === 'removed' ? null : after++ })
    }
    for (const side of ['removed', 'added'] as const) {
      const own = lines.filter((line) => line.kind === side || line.kind === 'same')
      for (const [n, { tokens }] of tokenize(own.map((line) => line.text), language).entries()) own[n].tokens = tokens
    }
    pair(lines)
    hunks.push({ title: match[5], lines })
  }
  return hunks
}

// pair marks what changed between removed lines and the lines that replace them.
function pair(lines: PatchLine[]): void {
  for (let i = 0; i < lines.length; i++) {
    if (lines[i].kind !== 'removed') continue
    let mid = i
    while (lines[mid]?.kind === 'removed') mid++
    let end = mid
    while (lines[end]?.kind === 'added') end++
    if (mid - i === end - mid) for (let n = 0; n < mid - i; n++) mark(lines[i + n], lines[mid + n])
    i = Math.max(i, end - 1)
  }
}

function mark(a: PatchLine, b: PatchLine): void {
  const short = Math.min(a.text.length, b.text.length)
  let head = 0
  while (head < short && a.text[head] === b.text[head]) head++
  let tail = 0
  while (tail < short - head && a.text[a.text.length - 1 - tail] === b.text[b.text.length - 1 - tail]) tail++
  // Lines with little in common were rewritten, and marking all of them says nothing.
  if (head + tail < short / 3) return
  a.changed = [head, a.text.length - tail]
  b.changed = [head, b.text.length - tail]
}
