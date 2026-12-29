import { useLayoutEffect, useMemo, useRef } from 'react'

import type { Language } from '../highlight/language.js'
import { plain } from '../highlight/registry.js'
import { parsePatch, type Hunk, type PatchLine } from '../static/patch.js'
import { spectrum, type Theme } from '../theme.js'
import '../view/view.css'
import { html } from '../view/dom-painter.js'
import { applyThemeVars, installTheme, metrics } from '../view/view.js'

const signs = { same: ' ', removed: '-', added: '+' } as const
const defaultVirtualizeThreshold = 200
const diffGutterWidth = 63
const virtualOverscan = 24
const defaultTabSize = 4
const fallbackCols = 80
const fallbackViewportHeight = 600
const asciiSimple = /^[\t\x20-\x7e]*$/

// lineClasses maps patch line kinds to static CSS classes.
const lineClasses = {
  same: 'cv-same',
  removed: 'cv-removed',
  added: 'cv-added',
} as const

/** DiffViewProps are the props for DiffView. */
export interface DiffViewProps {
  /** patch is a unified diff string, parsed when hunks is not supplied. */
  patch?: string
  /** hunks are pre-parsed diff hunks, such as from diffTexts. */
  hunks?: Hunk[]
  /** language highlights patch when hunks is omitted (defaults to plain). */
  language?: Language
  /** theme supplies token colors and surface variables (defaults to spectrum). */
  theme?: Theme
  /** className adds extra classes to the root diff container. */
  className?: string
  /** virtualizeThreshold switches to pooled DOM rows above this many items (default 200). */
  virtualizeThreshold?: number
}

type DiffItem =
  | { kind: 'gap' }
  | { kind: 'header'; text: string }
  | { kind: 'line'; line: PatchLine }

interface PooledHeader {
  element: HTMLElement
  index: number
  top: number
}

interface PooledLine {
  element: HTMLDivElement
  number: HTMLSpanElement
  sign: HTMLSpanElement
  code: HTMLElement
  mark: HTMLElement
  span: HTMLSpanElement
  index: number
  top: number
}

/**
 * DiffView renders one file's unified diff in the code view's type and colors.
 * It installs its theme stylesheet and CSS variables so standalone Git views
 * match the spectrum palette, and switches to pooled virtualized DOM rows on
 * large patches so scrolling stays within frame budgets.
 */
export function DiffView({
  patch,
  hunks,
  language = plain,
  theme = spectrum,
  className,
  virtualizeThreshold = defaultVirtualizeThreshold,
}: DiffViewProps) {
  // Parse the unified patch unless the caller already supplied hunks.
  const resolvedHunks = useMemo(
    () => hunks ?? (patch ? parsePatch(patch, language) : []),
    [hunks, patch, language],
  )
  const items = useMemo(() => flattenHunks(resolvedHunks), [resolvedHunks])
  const virtualized = items.length > virtualizeThreshold

  const rootRef = useRef<HTMLDivElement>(null)
  const scrollerRef = useRef<HTMLDivElement>(null)
  const spaceRef = useRef<HTMLDivElement>(null)

  // Install token rules and --cv-* surface variables before first paint.
  useLayoutEffect(() => {
    installTheme(theme)
    if (rootRef.current) applyThemeVars(rootRef.current, theme)
  }, [theme])

  // Drive pooled DOM rows imperatively when the diff exceeds the threshold.
  useLayoutEffect(() => {
    if (!virtualized) return
    const scroller = scrollerRef.current
    const space = spaceRef.current
    if (!scroller || !space) return

    return mountVirtualizedDiff(scroller, space, items, theme)
  }, [virtualized, items, theme])

  // Compose static cv-diff with any caller-provided container class.
  // oxlint-disable-next-line shadcn/no-unknown-classes
  const rootClass = className ? `cv-diff ${className}` : 'cv-diff'

  if (virtualized) {
    return (
      // oxlint-disable-next-line shadcn/no-unknown-classes shadcn/require-static-classes
      <div ref={rootRef} className={rootClass} data-virtualized="true">
        {/* oxlint-disable-next-line shadcn/no-unknown-classes */}
        <div ref={scrollerRef} className="cv-diff-scroll">
          {/* oxlint-disable-next-line shadcn/no-unknown-classes */}
          <div ref={spaceRef} className="cv-diff-space" />
        </div>
      </div>
    )
  }

  return (
    // oxlint-disable-next-line shadcn/no-unknown-classes shadcn/require-static-classes
    <div ref={rootRef} className={rootClass}>
      {resolvedHunks.map((hunk, hunkIndex) => {
        const firstLine = hunk.lines[0]
        const hunkKey = `${hunkIndex}-${firstLine?.before ?? 'x'}-${firstLine?.after ?? 'x'}-${hunk.title}`
        return (
          <section key={hunkKey}>
            <header>{hunk.title || hunk.range || ''}</header>
            {hunk.lines.map((line, lineIndex) => (
              <div
                key={`${lineIndex}-${line.kind}-${line.before ?? 'x'}-${line.after ?? 'x'}`}
                // oxlint-disable-next-line shadcn/no-unknown-classes shadcn/require-static-classes
                className={lineClasses[line.kind]}
              >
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
      {changed && changed[1] > changed[0] ? (
        <mark aria-hidden>
          {text.slice(0, changed[0])}
          <b>{text.slice(...changed)}</b>
        </mark>
      ) : null}
      <span
        dangerouslySetInnerHTML={{
          __html: html(
            { line: 0, text, tokens: line.tokens, depth: 0, marks: [] },
            depths,
          ),
        }}
      />
    </code>
  )
}

// flattenHunks turns hunks into a flat stream of headers, lines, and inter-hunk gaps.
function flattenHunks(hunks: Hunk[]): DiffItem[] {
  const items: DiffItem[] = []
  for (let i = 0; i < hunks.length; i++) {
    if (i > 0) items.push({ kind: 'gap' })
    const hunk = hunks[i]
    items.push({ kind: 'header', text: hunk.title || hunk.range || '' })
    for (const line of hunk.lines) {
      items.push({ kind: 'line', line })
    }
  }
  return items
}

// countWrappedRows estimates how many visual rows a diff line takes at cols width.
function countWrappedRows(text: string, cols: number): number {
  if (text.length === 0) return 1
  if (asciiSimple.test(text)) {
    if (!text.includes('\t')) return Math.max(1, Math.ceil(text.length / cols))
    let visualCols = 0
    for (let i = 0; i < text.length; i++) {
      visualCols +=
        text.charCodeAt(i) === 9
          ? defaultTabSize - (visualCols % defaultTabSize)
          : 1
    }
    return Math.max(1, Math.ceil(visualCols / cols))
  }
  // Wide CJK or astral characters can occupy up to two cells on the code grid.
  let visualCols = 0
  for (const ch of text) {
    const code = ch.codePointAt(0) ?? 0
    if (code === 9) {
      visualCols += defaultTabSize - (visualCols % defaultTabSize)
    } else if (code >= 0x1100) {
      visualCols += 2
    } else {
      visualCols += 1
    }
  }
  return Math.max(1, Math.ceil(visualCols / cols))
}

// mountVirtualizedDiff owns the imperative DOM row pools, prefix-sum layout,
// and passive scroll repaint loop for a large diff.
function mountVirtualizedDiff(
  scroller: HTMLDivElement,
  space: HTMLDivElement,
  items: DiffItem[],
  theme: Theme,
): () => void {
  // Initialize row pools and prefix-sum layout state.
  const activeHeaders = new Map<number, PooledHeader>()
  const activeLines = new Map<number, PooledLine>()
  const spareHeaders: PooledHeader[] = []
  const spareLines: PooledLine[] = []
  const tops = new Int32Array(items.length + 1)
  let cols = -1
  let frame = 0

  // Recompute prefix-sum visual row tops whenever available width changes.
  const relayout = () => {
    const width = scroller.clientWidth
    const nextCols =
      width > diffGutterWidth + metrics.width
        ? Math.max(10, Math.floor((width - diffGutterWidth) / metrics.width))
        : fallbackCols
    if (nextCols === cols) return
    cols = nextCols
    space.style.setProperty('--cv-diff-width', `${cols * metrics.width}px`)
    tops[0] = 0
    for (let i = 0; i < items.length; i++) {
      const item = items[i]
      const rows =
        item.kind === 'line' ? countWrappedRows(item.line.text, cols) : 1
      tops[i + 1] = tops[i] + rows
    }
    space.style.height = `${tops[items.length] * metrics.height}px`
  }

  // Find the item index drawn at a given visual row via binary search.
  const itemAt = (visualRow: number): number => {
    let low = 0
    let high = items.length - 1
    while (low < high) {
      const mid = (low + high + 1) >> 1
      if (tops[mid] <= visualRow) low = mid
      else high = mid - 1
    }
    return low
  }

  // Acquire or create a pooled header element.
  const acquireHeader = (): PooledHeader => {
    const reused = spareHeaders.pop()
    if (reused) return reused
    const element = document.createElement('header')
    element.className = 'cv-diff-vheader'
    space.append(element)
    return { element, index: -1, top: -1 }
  }

  // Acquire or create a pooled line row element with fixed inner slots.
  const acquireLine = (): PooledLine => {
    const reused = spareLines.pop()
    if (reused) return reused
    const element = document.createElement('div')
    const number = document.createElement('span')
    const sign = document.createElement('span')
    const code = document.createElement('code')
    const mark = document.createElement('mark')
    const span = document.createElement('span')
    code.className = 'cv-row'
    mark.setAttribute('aria-hidden', 'true')
    code.append(mark, span)
    element.append(number, sign, code)
    space.append(element)
    return { element, number, sign, code, mark, span, index: -1, top: -1 }
  }

  // Populate a pooled line row with its line number, sign, inline mark, and tokens.
  const fillLine = (row: PooledLine, line: PatchLine) => {
    row.element.className = `cv-diff-vline ${lineClasses[line.kind]}`
    row.number.textContent = String(line.after ?? line.before ?? '')
    row.sign.textContent = signs[line.kind]
    if (line.changed && line.changed[1] > line.changed[0]) {
      const [from, to] = line.changed
      const b = document.createElement('b')
      b.textContent = line.text.slice(from, to)
      row.mark.replaceChildren(
        document.createTextNode(line.text.slice(0, from)),
        b,
      )
      row.mark.hidden = false
    } else {
      row.mark.textContent = ''
      row.mark.hidden = true
    }
    row.span.innerHTML = html(
      { line: 0, text: line.text, tokens: line.tokens, depth: 0, marks: [] },
      theme.depths,
    )
  }

  // Paint only the visible window plus overscan, recycling off-screen rows.
  const paint = () => {
    if (items.length === 0) return
    relayout()
    const scrollTop = scroller.scrollTop
    const viewHeight = scroller.clientHeight || fallbackViewportHeight
    const firstRow = Math.max(0, Math.floor(scrollTop / metrics.height))
    const lastRow = Math.max(
      firstRow,
      Math.floor((scrollTop + viewHeight) / metrics.height),
    )
    const first = Math.max(0, itemAt(firstRow) - virtualOverscan)
    const last = Math.min(items.length - 1, itemAt(lastRow) + virtualOverscan)

    // Reclaim headers and lines that scrolled outside the active window.
    for (const [idx, row] of activeHeaders) {
      if (idx >= first && idx <= last) continue
      activeHeaders.delete(idx)
      spareHeaders.push(row)
    }
    for (const [idx, row] of activeLines) {
      if (idx >= first && idx <= last) continue
      activeLines.delete(idx)
      spareLines.push(row)
    }

    // Mount or reposition active items in the visible window.
    for (let idx = first; idx <= last; idx++) {
      const item = items[idx]
      const y = tops[idx] * metrics.height
      if (item.kind === 'gap') continue
      if (item.kind === 'header') {
        let row = activeHeaders.get(idx)
        if (!row) {
          row = acquireHeader()
          activeHeaders.set(idx, row)
          row.element.textContent = item.text
          row.index = idx
        }
        if (row.top !== y) {
          row.element.style.transform = `translateY(${y}px)`
          row.top = y
        }
        continue
      }
      let row = activeLines.get(idx)
      if (!row) {
        row = acquireLine()
        activeLines.set(idx, row)
        fillLine(row, item.line)
        row.index = idx
      }
      if (row.top !== y) {
        row.element.style.transform = `translateY(${y}px)`
        row.top = y
      }
    }

    // Park unused pooled nodes offscreen so they remain attached for reuse.
    for (const row of spareHeaders) {
      if (row.index >= 0) {
        row.element.style.transform = 'translateY(-9999px)'
        row.index = -1
        row.top = -1
      }
    }
    for (const row of spareLines) {
      if (row.index >= 0) {
        row.element.style.transform = 'translateY(-9999px)'
        row.index = -1
        row.top = -1
      }
    }
  }

  // Coalesce scroll and resize bursts into one animation frame.
  const schedule = () => {
    if (frame) return
    frame = requestAnimationFrame(() => {
      frame = 0
      paint()
    })
  }

  // Attach scroll and resize listeners and paint the initial viewport now.
  scroller.addEventListener('scroll', schedule, { passive: true })
  const resize =
    typeof ResizeObserver !== 'undefined'
      ? new ResizeObserver(() => schedule())
      : null
  resize?.observe(scroller)
  paint()

  return () => {
    cancelAnimationFrame(frame)
    scroller.removeEventListener('scroll', schedule)
    resize?.disconnect()
    for (const row of [...activeHeaders.values(), ...spareHeaders]) {
      row.element.remove()
    }
    for (const row of [...activeLines.values(), ...spareLines]) {
      row.element.remove()
    }
    activeHeaders.clear()
    activeLines.clear()
  }
}
