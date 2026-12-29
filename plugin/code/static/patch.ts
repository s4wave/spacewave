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
  /** range is the unified hunk range header (e.g. @@ -1,3 +1,4 @@). */
  range?: string
  lines: PatchLine[]
}

const header = /^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@ ?(.*)$/
const maxMyersDistance = 4096

/**
 * parsePatch reads one file's unified diff. It highlights each side by itself,
 * so a removed line cannot open a string that swallows the line after it.
 */
export function parsePatch(patch: string, language: Language): Hunk[] {
  const source = patch.split(/\r?\n/)
  const hunks: Hunk[] = []
  for (let i = 0; i < source.length; i++) {
    // Skip file headers until the next unified hunk marker.
    const match = header.exec(source[i])
    if (!match) continue
    const startBefore = Number(match[1])
    const startAfter = Number(match[3])
    // The counts, not the text, end a hunk: a removed line may read "-- x".
    let olds = Number(match[2] ?? 1)
    let news = Number(match[4] ?? 1)
    let before = startBefore
    let after = startAfter
    const range = formatRange(startBefore, olds, startAfter, news)
    const lines: PatchLine[] = []

    // Collect hunk lines using line counts so removed markers cannot end it.
    while ((olds > 0 || news > 0) && i + 1 < source.length) {
      const raw = source[++i]
      const text = raw.slice(1)
      if (raw[0] === '\\') continue
      const kind =
        raw[0] === '-' ? 'removed' : raw[0] === '+' ? 'added' : 'same'
      if (kind !== 'added') olds--
      if (kind !== 'removed') news--
      lines.push({
        kind,
        text,
        tokens: [],
        changed: null,
        before: kind === 'added' ? null : before++,
        after: kind === 'removed' ? null : after++,
      })
    }

    // Highlight each side independently so syntax states cannot leak across.
    for (const side of ['removed', 'added'] as const) {
      const own = lines.filter(
        (line) => line.kind === side || line.kind === 'same',
      )
      for (const [n, { tokens }] of tokenize(
        own.map((line) => line.text),
        language,
      ).entries()) {
        own[n].tokens = tokens
      }
    }
    pair(lines)
    hunks.push({ title: match[5], range, lines })
  }
  return hunks
}

interface DiffOp {
  kind: 'same' | 'removed' | 'added'
  beforeIdx: number | null
  afterIdx: number | null
}

/**
 * diffTexts computes unified diff hunks between before and after with full-file
 * syntax highlighting for each side and inline changed-character spans.
 */
export function diffTexts(
  before: string,
  after: string,
  language: Language,
  context = 3,
): Hunk[] {
  // Split inputs and trim unchanged prefix and suffix lines in O(N).
  const beforeLines = splitDiffLines(before)
  const afterLines = splitDiffLines(after)
  let prefix = 0
  while (
    prefix < beforeLines.length &&
    prefix < afterLines.length &&
    beforeLines[prefix] === afterLines[prefix]
  ) {
    prefix++
  }
  let suffix = 0
  while (
    suffix < beforeLines.length - prefix &&
    suffix < afterLines.length - prefix &&
    beforeLines[beforeLines.length - 1 - suffix] ===
      afterLines[afterLines.length - 1 - suffix]
  ) {
    suffix++
  }
  const midBefore = beforeLines.slice(prefix, beforeLines.length - suffix)
  const midAfter = afterLines.slice(prefix, afterLines.length - suffix)
  if (midBefore.length === 0 && midAfter.length === 0) return []

  // Build the edit script over the changed middle plus bounded outer context.
  const leadContext = Math.min(prefix, context)
  const tailContext = Math.min(suffix, context)
  const ops: DiffOp[] = []
  for (let i = prefix - leadContext; i < prefix; i++) {
    ops.push({ kind: 'same', beforeIdx: i, afterIdx: i })
  }
  for (const op of myersDiff(midBefore, midAfter, prefix)) {
    ops.push(op)
  }
  const suffixBeforeStart = beforeLines.length - suffix
  const suffixAfterStart = afterLines.length - suffix
  for (let i = 0; i < tailContext; i++) {
    ops.push({
      kind: 'same',
      beforeIdx: suffixBeforeStart + i,
      afterIdx: suffixAfterStart + i,
    })
  }

  // Group changed runs with surrounding context and merge overlapping windows.
  const windows: [start: number, end: number][] = []
  for (let i = 0; i < ops.length; i++) {
    if (ops[i].kind === 'same') continue
    const start = Math.max(0, i - context)
    let end = i + 1
    while (end < ops.length && ops[end].kind !== 'same') end++
    const windowEnd = Math.min(ops.length, end + context)
    const prev = windows[windows.length - 1]
    if (prev && start <= prev[1]) {
      prev[1] = Math.max(prev[1], windowEnd)
    } else {
      windows.push([start, windowEnd])
    }
    i = end - 1
  }
  if (windows.length === 0) return []

  // Highlight each full side once so multi-line states stay exact across hunks.
  const beforeTokens = tokenize(beforeLines, language)
  const afterTokens = tokenize(afterLines, language)

  // Materialize each merged window into a highlighted Hunk with inline marks.
  return windows.map(([start, end]) => {
    const lines: PatchLine[] = []
    let oldCount = 0
    let newCount = 0
    let firstBefore: number | null = null
    let firstAfter: number | null = null

    for (let i = start; i < end; i++) {
      const op = ops[i]
      const beforeNum = op.beforeIdx === null ? null : op.beforeIdx + 1
      const afterNum = op.afterIdx === null ? null : op.afterIdx + 1
      if (beforeNum !== null) {
        if (firstBefore === null) firstBefore = beforeNum
        oldCount++
      }
      if (afterNum !== null) {
        if (firstAfter === null) firstAfter = afterNum
        newCount++
      }
      const text =
        op.kind === 'removed'
          ? beforeLines[op.beforeIdx!]
          : afterLines[op.afterIdx!]
      const tokens =
        op.kind === 'removed'
          ? beforeTokens[op.beforeIdx!].tokens
          : afterTokens[op.afterIdx!].tokens
      lines.push({
        kind: op.kind,
        text,
        tokens,
        changed: null,
        before: beforeNum,
        after: afterNum,
      })
    }

    pair(lines)
    const range = formatRange(
      firstBefore ?? 0,
      oldCount,
      firstAfter ?? 0,
      newCount,
    )
    return { title: '', range, lines }
  })
}

// splitDiffLines splits text into lines, removing one trailing line break.
function splitDiffLines(text: string): string[] {
  if (text.length === 0) return []
  const trimmed = text.endsWith('\r\n')
    ? text.slice(0, -2)
    : text.endsWith('\n')
      ? text.slice(0, -1)
      : text
  return trimmed.split(/\r?\n/)
}

// formatRange formats a unified diff hunk header such as @@ -1,3 +1,4 @@.
function formatRange(
  oldStart: number,
  oldCount: number,
  newStart: number,
  newCount: number,
): string {
  const oldPart = oldCount === 1 ? `${oldStart}` : `${oldStart},${oldCount}`
  const newPart = newCount === 1 ? `${newStart}` : `${newStart},${newCount}`
  return `@@ -${oldPart} +${newPart} @@`
}

// myersDiff computes an O(ND) shortest edit script over midA and midB,
// falling back to a full replace block if edit distance exceeds maxMyersDistance.
function myersDiff(
  midA: string[],
  midB: string[],
  baseIndex: number,
): DiffOp[] {
  // Handle pure insertion or pure deletion without allocating frontier arrays.
  const n = midA.length
  const m = midB.length
  if (n === 0) {
    return midB.map((_, j) => ({
      kind: 'added',
      beforeIdx: null,
      afterIdx: baseIndex + j,
    }))
  }
  if (m === 0) {
    return midA.map((_, i) => ({
      kind: 'removed',
      beforeIdx: baseIndex + i,
      afterIdx: null,
    }))
  }

  // Advance Myers frontiers until (n, m) is reached or the distance cap trips.
  const maxD = Math.min(n + m, maxMyersDistance)
  const offset = maxD
  const v = new Int32Array(2 * maxD + 1)
  const trace: Int32Array[] = []
  let foundD = -1

  for (let d = 0; d <= maxD; d++) {
    trace.push(v.slice(offset - d, offset + d + 1))
    for (let k = -d; k <= d; k += 2) {
      let x =
        k === -d || (k !== d && v[offset + k - 1] < v[offset + k + 1])
          ? v[offset + k + 1]
          : v[offset + k - 1] + 1
      let y = x - k
      while (x < n && y < m && midA[x] === midB[y]) {
        x++
        y++
      }
      v[offset + k] = x
      if (x >= n && y >= m) {
        foundD = d
        break
      }
    }
    if (foundD >= 0) break
  }

  // Fall back to delete-all then insert-all when two huge slices diverge fully.
  if (foundD < 0) {
    const fallback: DiffOp[] = []
    for (let i = 0; i < n; i++) {
      fallback.push({
        kind: 'removed',
        beforeIdx: baseIndex + i,
        afterIdx: null,
      })
    }
    for (let j = 0; j < m; j++) {
      fallback.push({
        kind: 'added',
        beforeIdx: null,
        afterIdx: baseIndex + j,
      })
    }
    return fallback
  }

  // Backtrack from (n, m) through saved frontiers to emit ordered edit ops.
  const reversed: DiffOp[] = []
  let x = n
  let y = m
  for (let step = foundD; step > 0; step--) {
    const prevV = trace[step]
    const k = x - y
    const prevK =
      k === -step || (k !== step && prevV[k - 1 + step] < prevV[k + 1 + step])
        ? k + 1
        : k - 1
    const prevX = prevV[prevK + step]
    const prevY = prevX - prevK

    while (x > prevX && y > prevY) {
      x--
      y--
      reversed.push({
        kind: 'same',
        beforeIdx: baseIndex + x,
        afterIdx: baseIndex + y,
      })
    }
    if (x === prevX) {
      y--
      reversed.push({ kind: 'added', beforeIdx: null, afterIdx: baseIndex + y })
    } else {
      x--
      reversed.push({
        kind: 'removed',
        beforeIdx: baseIndex + x,
        afterIdx: null,
      })
    }
  }
  while (x > 0 && y > 0) {
    x--
    y--
    reversed.push({
      kind: 'same',
      beforeIdx: baseIndex + x,
      afterIdx: baseIndex + y,
    })
  }
  reversed.reverse()
  return reversed
}

// pair marks what changed between removed lines and the lines that replace them.
function pair(lines: PatchLine[]): void {
  for (let i = 0; i < lines.length; i++) {
    if (lines[i].kind !== 'removed') continue
    let mid = i
    while (lines[mid]?.kind === 'removed') mid++
    let end = mid
    while (lines[end]?.kind === 'added') end++
    if (mid - i === end - mid) {
      for (let n = 0; n < mid - i; n++) mark(lines[i + n], lines[mid + n])
    }
    i = Math.max(i, end - 1)
  }
}

function mark(a: PatchLine, b: PatchLine): void {
  const short = Math.min(a.text.length, b.text.length)
  let head = 0
  while (head < short && a.text[head] === b.text[head]) head++
  let tail = 0
  while (
    tail < short - head &&
    a.text[a.text.length - 1 - tail] === b.text[b.text.length - 1 - tail]
  ) {
    tail++
  }
  // Lines with little in common were rewritten, and marking all of them says nothing.
  if (head + tail < short / 3) return
  a.changed = [head, a.text.length - tail]
  b.changed = [head, b.text.length - tail]
}
