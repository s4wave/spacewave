// maxDiffCells bounds the table diffLines fills, so two long texts with
// nothing in common cost a coarse difference instead of a stall.
const maxDiffCells = 4_000_000

/**
 * LineChange replaces the lines [start, end) of one text with the lines
 * [nextStart, nextEnd) of another. An insertion has start equal to end.
 */
export interface LineChange {
  start: number
  end: number
  nextStart: number
  nextEnd: number
}

// sharedEnds counts the elements two sequences share at their start, and then
// at their end.
function sharedEnds(
  a: ArrayLike<string>,
  b: ArrayLike<string>,
): { head: number; tail: number } {
  const max = Math.min(a.length, b.length)
  let head = 0
  while (head < max && a[head] === b[head]) head++
  let tail = 0
  while (
    tail < max - head &&
    a[a.length - 1 - tail] === b[b.length - 1 - tail]
  ) {
    tail++
  }
  return { head, tail }
}

/** diffLines returns the changes that turn prev into next, in order. */
export function diffLines(prev: string[], next: string[]): LineChange[] {
  // Compare only the lines between the shared start and end.
  const { head, tail } = sharedEnds(prev, next)
  const a = prev.slice(head, prev.length - tail)
  const b = next.slice(head, next.length - tail)
  if (a.length === 0 && b.length === 0) return []
  const whole: LineChange = {
    start: head,
    end: head + a.length,
    nextStart: head,
    nextEnd: head + b.length,
  }
  if (a.length === 0 || b.length === 0) return [whole]
  if (a.length * b.length > maxDiffCells) return [whole]

  // Fill common[i][j], the longest common subsequence of a from i and b from j.
  const width = b.length + 1
  const common = new Uint32Array((a.length + 1) * width)
  for (let i = a.length - 1; i >= 0; i--) {
    for (let j = b.length - 1; j >= 0; j--) {
      common[i * width + j] =
        a[i] === b[j]
          ? common[(i + 1) * width + j + 1] + 1
          : Math.max(common[(i + 1) * width + j], common[i * width + j + 1])
    }
  }

  // Walk the common lines, recording each run of other lines between them.
  const changes: LineChange[] = []
  let i = 0
  let j = 0
  while (i < a.length || j < b.length) {
    const start = i
    const nextStart = j
    while (i < a.length || j < b.length) {
      if (i < a.length && j < b.length && a[i] === b[j]) break
      const takeA =
        j === b.length ||
        (i < a.length &&
          common[(i + 1) * width + j] >= common[i * width + j + 1])
      if (takeA) i++
      else j++
    }
    if (i > start || j > nextStart) {
      changes.push({
        start: head + start,
        end: head + i,
        nextStart: head + nextStart,
        nextEnd: head + j,
      })
    }
    while (i < a.length && j < b.length && a[i] === b[j]) {
      i++
      j++
    }
  }
  return changes
}

// sideLines returns what one side holds in place of the base lines
// [start, end), given that side's changes within them.
function sideLines(
  base: string[],
  side: string[],
  changes: LineChange[],
  start: number,
  end: number,
): string[] {
  const first = changes[0]
  const last = changes.at(-1)
  if (!first || !last) return base.slice(start, end)
  return side.slice(
    first.nextStart - (first.start - start),
    last.nextEnd + (end - last.end),
  )
}

// bothSides keeps the lines of both sides, mine first, writing the lines they
// share at the start and the end once.
function bothSides(mine: string[], theirs: string[]): string[] {
  const { head, tail } = sharedEnds(mine, theirs)
  return [
    ...mine.slice(0, mine.length - tail),
    ...theirs.slice(head, theirs.length - tail),
    ...mine.slice(mine.length - tail),
  ]
}

/**
 * mergeText applies to base the line changes of both mine and theirs. Where
 * the two changed the same lines, the result holds both versions of those
 * lines, mine first, so the merge never drops a line that either side wrote.
 */
export function mergeText(base: string, mine: string, theirs: string): string {
  const baseLines = base.split('\n')
  const mineLines = mine.split('\n')
  const theirLines = theirs.split('\n')
  const mineChanges = diffLines(baseLines, mineLines)
  const theirChanges = diffLines(baseLines, theirLines)

  const merged: string[] = []
  let at = 0
  while (mineChanges.length > 0 || theirChanges.length > 0) {
    // Start at the earliest change, an insertion before a change of the line
    // it precedes.
    const ends = [mineChanges[0], theirChanges[0]].filter((c) => !!c)
    const first = ends.reduce((x, y) =>
      y.start < x.start || (y.start === x.start && y.end < x.end) ? y : x,
    )
    const start = first.start
    let end = first.end

    // Gather every change to those base lines, and both insertions at one
    // place. Changes that only touch stay apart.
    const mineHere: LineChange[] = []
    const theirsHere: LineChange[] = []
    const gather = (from: LineChange[], into: LineChange[]): boolean => {
      const next = from[0]
      if (!next) return false
      const samePlace = next.start === start && next.end === start
      if (next.start >= end && !(samePlace && end === start)) return false
      from.shift()
      into.push(next)
      end = Math.max(end, next.end)
      return true
    }
    while (gather(mineChanges, mineHere) || gather(theirChanges, theirsHere)) {
      // Each gathered change can widen the range that the next one meets.
    }

    // Copy the unchanged lines before them, then the side that changed.
    merged.push(...baseLines.slice(at, start))
    const m = sideLines(baseLines, mineLines, mineHere, start, end)
    const t = sideLines(baseLines, theirLines, theirsHere, start, end)
    if (theirsHere.length === 0) merged.push(...m)
    else if (mineHere.length === 0) merged.push(...t)
    else merged.push(...bothSides(m, t))
    at = end
  }
  merged.push(...baseLines.slice(at))
  return merged.join('\n')
}

/**
 * moveIndex returns where the position index of before belongs in after, so a
 * cursor stays with the text around it: text inserted ahead of the position
 * shifts it, and a position inside replaced text stays as near as it can.
 */
export function moveIndex(
  before: ArrayLike<string>,
  after: ArrayLike<string>,
  index: number,
): number {
  const { head, tail } = sharedEnds(before, after)
  if (index <= head) return index
  const fromEnd = before.length - index
  if (fromEnd <= tail) return after.length - fromEnd
  return Math.min(index, after.length - tail)
}
