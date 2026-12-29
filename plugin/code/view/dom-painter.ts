import { Kind } from '../highlight/kind.js'
import type { Theme } from '../theme.js'
import type { Frame, Painter, Row, RowKey } from './painter.js'

interface Mounted {
  element: HTMLDivElement
  number: HTMLDivElement
  line: number
  top: number
  key: RowKey
  current: boolean
  highlighted: boolean
}

const escapes: Record<string, string> = {
  '&': '&amp;',
  '<': '&lt;',
  '>': '&gt;',
}

/**
 * domPainter draws each line as one absolutely placed element. Native scrolling
 * moves the rows on the compositor. A paint touches only rows that entered,
 * left or changed.
 */
export function domPainter({
  content,
  gutter,
  theme,
}: {
  content: HTMLElement
  gutter: HTMLElement
  theme: Theme
}): Painter {
  const rows = new Map<number, Mounted>()
  const spare: Mounted[] = []

  function mount(line: number, key: RowKey): Mounted {
    const reused = spare.pop()
    if (reused) return Object.assign(reused, { line, key })
    const element = document.createElement('div')
    const number = document.createElement('div')
    element.className = 'cv-row'
    number.className = 'cv-number'
    content.append(element)
    gutter.append(number)
    return {
      element,
      number,
      line: -1,
      top: -1,
      key,
      current: false,
      highlighted: false,
    }
  }

  function place(row: Mounted, line: number, y: number): void {
    row.element.style.transform =
      row.number.style.transform = `translateY(${y}px)`
    if (row.line !== line) row.number.textContent = String(line + 1)
    row.line = line
    row.top = y
  }

  return {
    overscan: 24,
    paint(frame: Frame) {
      for (const [line, row] of rows) {
        if (line >= frame.first && line <= frame.last) continue
        rows.delete(line)
        spare.push(row)
      }
      for (let line = frame.first; line <= frame.last; line++) {
        let row = rows.get(line)
        const key = frame.same(line, row?.key)
        if (!row) {
          row = mount(line, key!)
          rows.set(line, row)
          place(row, line, frame.top(line))
          row.element.innerHTML = html(frame.row(line), theme.depths)
        } else if (key) {
          row.key = key
          row.element.innerHTML = html(frame.row(line), theme.depths)
        }
        // A line above may have gained or lost a wrapped row.
        if (row.top !== frame.top(line)) place(row, line, frame.top(line))
        const current = line === frame.current
        if (row.current !== current) {
          row.current = current
          row.number.classList.toggle('cv-current', current)
        }
        const highlighted = frame.highlightLine === line
        if (row.highlighted !== highlighted) {
          row.highlighted = highlighted
          row.element.classList.toggle('cv-target', highlighted)
          if (highlighted) {
            row.element.dataset.line = String(line + 1)
            row.element.setAttribute('aria-current', 'location')
          } else {
            delete row.element.dataset.line
            row.element.removeAttribute('aria-current')
          }
        }
      }
      // Rows no line needs stay attached but out of sight for the next scroll.
      for (const row of spare)
        if (row.line >= 0) {
          row.element.style.transform = row.number.style.transform =
            'translateY(-99px)'
          row.line = -1
          if (row.highlighted) {
            row.highlighted = false
            row.element.classList.remove('cv-target')
            delete row.element.dataset.line
            row.element.removeAttribute('aria-current')
          }
        }
    },
    dispose() {
      for (const row of [...rows.values(), ...spare]) {
        row.element.remove()
        row.number.remove()
      }
      rows.clear()
    },
  } satisfies Painter
}

/** html renders a row's tokens as spans. Plain text gets no span. */
export function html(
  { text, tokens, depth, marks }: Row,
  depths: string[],
): string {
  let out = ''
  let from = 0
  let markByCol: Map<number, string> | null = null
  if (marks.length) {
    markByCol = new Map<number, string>()
    for (const m of marks) markByCol.set(m.col, m.color)
  }
  for (let i = 0; i < tokens.length; i += 2) {
    const end = tokens[i]
    const kind = tokens[i + 1]
    const raw = text.slice(from, end)
    const safe = /[&<>]/.test(raw)
      ? raw.replace(/[&<>]/g, (c) => escapes[c])
      : raw
    if (kind === Kind.Open || kind === Kind.Close) {
      if (kind === Kind.Close) depth = Math.max(0, depth - 1)
      const color = markByCol?.get(from)
      out += color
        ? `<b style="color:${color}">${safe}</b>`
        : `<i class="d${depth % depths.length}">${safe}</i>`
      if (kind === Kind.Open) depth++
    } else out += kind === Kind.Text ? safe : `<i class="k${kind}">${safe}</i>`
    from = end
  }
  return out
}
