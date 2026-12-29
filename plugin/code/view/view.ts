import type { Editor } from '../editor/editor.js'
import type { Tokens } from '../highlight/language.js'
import { Kind } from '../highlight/kind.js'
import type { Pos } from '../text/document.js'
import type { Theme } from '../theme.js'
import { Layout } from './layout.js'
import { domPainter } from './dom-painter.js'
import type { Frame, Metrics, Painter, RowKey } from './painter.js'

export const metrics: Metrics = {
  width: 7,
  height: 16,
  size: 14,
  font: "'Pragmasevka Code', ui-monospace, Menlo, monospace",
}

/** gutterInset is the space left of the line numbers. */
const gutterInset = 7
const defaultTabSize = 4

/** ViewOptions configure a View's wrapping and tab width. */
export interface ViewOptions {
  /** wrap breaks long lines at the edge instead of scrolling sideways. */
  wrap?: boolean
  /** tabSize is the visual width of a tab stop in columns (default 4). */
  tabSize?: number
  /** ariaLabel sets the accessible label on the code surface. */
  ariaLabel?: string
  /** highlightLine is a 1-based line number to jump to, center, and mark. */
  highlightLine?: number
}

/** View shows an Editor in an element. It owns scrolling, the pointer and the input proxy. */
export class View {
  readonly root = document.createElement('div')
  readonly scroller = document.createElement('div')
  readonly input = document.createElement('textarea')
  private readonly space = document.createElement('div')
  private readonly current = document.createElement('div')
  private readonly text = document.createElement('div')
  private readonly gutter = document.createElement('div')
  private readonly marks = document.createElement('div')
  private readonly cursor = document.createElement('div')
  private readonly painter: Painter
  private readonly layout: Layout
  private readonly releases: (() => void)[] = []
  private frame = 0
  private warm = 0
  private width = 0
  private height = 0
  private widest = 0
  private gutterWidth = 0
  private revealed: Pos | null = null
  private composing = false
  private drawn = { first: 0, last: -1 }
  private readonly wrap: boolean
  private readonly tabSize: number
  private enclosingRev = -1
  private enclosingLine = -1
  private enclosingCol = -1
  private enclosingCache = new Map<number, { col: number; color: string }[]>()
  private highlightLine = -1
  private centerLine = -1
  /** paints counts paints, for tests. */
  paints = 0
  /** enclosingScans counts bracket scans, for tests. */
  enclosingScans = 0

  constructor(
    host: HTMLElement,
    readonly editor: Editor,
    private readonly theme: Theme,
    options: ViewOptions = {},
  ) {
    this.wrap = options.wrap ?? false
    const requestedTab = options.tabSize ?? defaultTabSize
    this.tabSize =
      Number.isFinite(requestedTab) && requestedTab >= 1
        ? Math.floor(requestedTab)
        : defaultTabSize
    this.layout = new Layout(editor.doc, metrics.width, this.tabSize, (text) =>
      measure(text, this.tabSize),
    )
    this.releases.push(() => this.layout.dispose())
    // Build the fixed layers. Only rows, marks and transforms change later.
    const { root, scroller, space, input } = this
    root.className = this.wrap ? 'cv cv-wrap' : 'cv'
    scroller.className = 'cv-scroll'
    space.className = 'cv-space'
    this.current.className = 'cv-line'
    this.text.className = 'cv-text'
    this.gutter.className = 'cv-gutter'
    this.gutter.setAttribute('aria-hidden', 'true')
    this.cursor.className = 'cv-cursor'
    input.className = 'cv-input'
    if (editor.readOnly && options.ariaLabel) {
      this.text.setAttribute('aria-label', options.ariaLabel)
      input.setAttribute('aria-label', `${options.ariaLabel} (read-only)`)
    } else {
      input.setAttribute('aria-label', options.ariaLabel ?? 'File contents')
    }
    input.setAttribute('aria-multiline', 'true')
    input.setAttribute('aria-readonly', String(editor.readOnly))
    input.setAttribute('autocapitalize', 'off')
    input.setAttribute('autocomplete', 'off')
    input.setAttribute('autocorrect', 'off')
    input.spellcheck = false
    this.syncInputReadOnly()
    this.setTheme(theme)
    space.append(
      this.current,
      this.marks,
      this.text,
      this.gutter,
      this.cursor,
      input,
    )
    scroller.append(space)
    root.append(scroller)
    host.append(root)
    this.painter = domPainter({
      content: this.text,
      gutter: this.gutter,
      theme,
    })

    // Paint in the frame after any change, once, however many changes came.
    this.releases.push(editor.onChange(() => this.schedule()))
    const resize = new ResizeObserver(([entry]) => {
      this.width = entry.contentRect.width
      this.height = entry.contentRect.height
      this.schedule()
    })
    resize.observe(scroller)
    this.releases.push(() => resize.disconnect())
    scroller.addEventListener('scroll', () => this.schedule(), {
      passive: true,
    })
    scroller.addEventListener('pointerdown', (event) => this.press(event))
    input.addEventListener('keydown', (event) => this.keydown(event))
    input.addEventListener('beforeinput', (event) =>
      this.beforeInput(event as InputEvent),
    )
    input.addEventListener('compositionstart', () => {
      this.composing = true
      input.value = ''
    })
    input.addEventListener('compositionend', (event) => {
      this.composing = false
      input.value = ''
      if (event.data) editor.keymap.text(event.data)
    })
    input.addEventListener('copy', (event) => this.copy(event))
    input.addEventListener('cut', (event) => {
      if (this.copy(event) && !editor.readOnly) editor.keymap.key('Backspace')
    })
    input.addEventListener('paste', (event) => {
      event.preventDefault()
      const text = event.clipboardData
        ?.getData('text/plain')
        .replaceAll('\r\n', '\n')
      if (text) editor.keymap.text(text)
    })
    input.addEventListener('focus', () => root.classList.add('cv-focus'))
    input.addEventListener('blur', () => root.classList.remove('cv-focus'))

    // Jump to any requested 1-based target line before the first paint.
    if (options.highlightLine !== undefined) {
      this.setHighlightLine(options.highlightLine)
    }

    // Size and paint now, so the first frame already shows text.
    const box = scroller.getBoundingClientRect()
    this.width = scroller.clientWidth || box.width
    this.height = scroller.clientHeight || box.height
    this.paint()
    this.warmUp()
  }

  dispose(): void {
    cancelAnimationFrame(this.frame)
    clearTimeout(this.warm)
    for (const release of this.releases) release()
    this.painter.dispose()
    this.root.remove()
  }

  focus(): void {
    this.input.focus({ preventScroll: true })
  }

  /** setReadOnly updates read-only state in place without replacing the editor. */
  setReadOnly(readOnly: boolean): void {
    this.editor.readOnly = readOnly
    this.input.setAttribute('aria-readonly', String(readOnly))
    this.syncInputReadOnly()
    this.editor.changed()
  }

  /** syncInputReadOnly keeps the hidden proxy writable during search or command entry. */
  syncInputReadOnly(): void {
    const mode = this.editor.keymap?.mode ?? ''
    const prompt = mode === 'search' || mode === 'command'
    this.input.readOnly = this.editor.readOnly && !prompt
  }

  /** setHighlightLine marks and centers a 1-based line number, or clears the mark when undefined. */
  setHighlightLine(line: number | undefined): void {
    const target =
      line && line >= 1 && line <= this.editor.doc.lines.length ? line - 1 : -1
    if (target === this.highlightLine) return
    this.highlightLine = target
    this.centerLine = target
    if (target >= 0) {
      this.editor.move({ line: target, col: 0 })
    } else {
      this.schedule()
    }
  }

  private setTheme(theme: Theme): void {
    applyThemeVars(this.root, theme, this.tabSize)
    installTheme(theme)
  }

  /** schedule asks for one paint in the next frame. */
  schedule(): void {
    this.frame ||= requestAnimationFrame(() => {
      this.frame = 0
      this.paint()
    })
  }

  private paint(): void {
    this.paints++
    const { editor, scroller } = this
    const { doc, highlighter, head } = editor
    const count = doc.lines.length

    // Size the scrolled area to the text, in whole digits of gutter.
    const digits = Math.max(3, String(count).length)
    const gutterWidth = gutterInset + (digits + 2) * metrics.width
    if (gutterWidth !== this.gutterWidth) {
      this.gutterWidth = gutterWidth
      this.root.style.setProperty('--cv-gutter', `${gutterWidth}px`)
      this.text.style.left = `${gutterWidth}px`
    }
    const { layout } = this
    if (
      this.wrap &&
      layout.wrap(
        Math.max(
          10,
          Math.floor((this.width - gutterWidth - gutterInset) / metrics.width),
        ),
      )
    ) {
      this.text.style.setProperty('--cv-width', `${layout.width}px`)
    }
    const total = layout.total
    const tall = `${total * metrics.height}px`
    if (this.space.style.height !== tall) this.space.style.height = tall

    // Follow the cursor when it moved, or go where the keymap asked.
    let top = scroller.scrollTop
    let left = scroller.scrollLeft
    const { x, row } = layout.place(head.line, head.col)
    const y = (layout.top(head.line) + row) * metrics.height
    if (this.centerLine >= 0) {
      const targetY =
        layout.top(Math.min(this.centerLine, count - 1)) * metrics.height
      top = Math.max(
        0,
        targetY - Math.floor(Math.max(0, this.height - metrics.height) / 2),
      )
      if (this.height > 0) this.centerLine = -1
    }
    if (editor.scrollTo !== null) {
      top =
        layout.top(Math.max(0, Math.min(editor.scrollTo, count - 1))) *
        metrics.height
      editor.scrollTo = null
    }
    if (this.revealed !== head) {
      this.revealed = head
      if (y < top) top = y
      else if (y + metrics.height > top + this.height)
        top = y + metrics.height - this.height
      if (x < left) left = Math.max(0, x - 40)
      else if (x + gutterWidth + 20 > left + this.width)
        left = x + gutterWidth + 40 - this.width
    }
    top = Math.max(0, Math.min(top, total * metrics.height - this.height))
    if (top !== scroller.scrollTop) scroller.scrollTop = top
    if (left !== scroller.scrollLeft) scroller.scrollLeft = left

    // Learn the states the screen needs, within a budget that keeps the frame.
    const firstSeen = layout.lineAt(Math.floor(top / metrics.height))
    const lastSeen = layout.lineAt(
      Math.floor((top + this.height) / metrics.height),
    )
    // A jump shares no rows with the last paint, so it draws only what shows.
    // The next frame adds the rows around it.
    const jumped = firstSeen > this.drawn.last || lastSeen < this.drawn.first
    const overscan = jumped ? 0 : this.painter.overscan
    if (jumped) this.schedule()
    const first = Math.max(0, firstSeen - overscan)
    const last = Math.min(count - 1, lastSeen + overscan)
    this.drawn = { first, last }
    editor.page = {
      top: Math.min(
        lastSeen,
        layout.top(firstSeen) * metrics.height < top
          ? firstSeen + 1
          : firstSeen,
      ),
      rows: this.wrap
        ? Math.max(1, lastSeen - firstSeen)
        : Math.floor(this.height / metrics.height),
    }
    if (!highlighter.advance(last, 4)) this.warmUp()

    // Draw the rows, then everything that sits over or under them.
    const enclosing = this.enclosing()
    const states: { depth: number } = { depth: highlighter.depth(first) }
    const depths: number[] = []
    for (let line = first; line <= last; line++) {
      depths.push(states.depth)
      const { net, low } = highlighter.bracketsOf(line)
      states.depth = Math.max(states.depth + net, net - low)
    }
    const frame: Frame = {
      first,
      last,
      scrollTop: top,
      scrollLeft: left,
      width: this.width,
      height: this.height,
      gutter: gutterWidth,
      current: head.line,
      highlightLine: this.highlightLine,

      top: (line) => layout.top(line) * metrics.height,
      row: (line) => {
        const tokens: Tokens = []
        highlighter.tokens(line, tokens)
        return {
          line,
          text: doc.lines[line],
          tokens,
          depth: depths[line - first],
          marks: enclosing.get(line) ?? [],
        }
      },
      same: (line, before) => {
        const text = doc.lines[line]
        const state = highlighter.stateOf(line)
        const depth = depths[line - first]
        const found = enclosing.get(line)
        const marks = found ? found.map((m) => m.col + m.color).join() : ''
        if (
          before &&
          before.text === text &&
          before.state === state &&
          before.depth === depth &&
          before.marks === marks
        )
          return null
        return { text, state, depth, marks } satisfies RowKey
      },
    }
    this.painter.paint(frame)
    this.widen(first, last)
    this.current.style.transform = `translateY(${layout.top(head.line) * metrics.height}px)`
    if (this.wrap)
      this.current.style.height = `${layout.rows(head.line) * metrics.height}px`
    this.current.hidden = editor.selection() !== null
    this.drawMarks(first, last)
    this.drawCursor(x, y)
    // Emacs draws an enclosing bracket bold under the cursor too.
    this.cursor.style.fontWeight = enclosing
      .get(head.line)
      ?.some((mark) => mark.col === head.col)
      ? '700'
      : ''
  }

  // widen grows the scrolled width to the longest line drawn so far.
  private widen(first: number, last: number): void {
    if (this.wrap) return
    const { lines } = this.editor.doc
    let widest = this.widest
    for (let line = first; line <= last; line++)
      if (lines[line].length > widest) widest = lines[line].length
    if (widest === this.widest) return
    this.widest = widest
    this.space.style.width = `${this.gutterWidth + (widest + 4) * metrics.width}px`
  }

  private enclosing(): Map<number, { col: number; color: string }[]> {
    const { doc, head } = this.editor
    if (
      this.enclosingRev === doc.rev &&
      this.enclosingLine === head.line &&
      this.enclosingCol === head.col
    ) {
      return this.enclosingCache
    }
    this.enclosingScans++
    const marks = new Map<number, { col: number; color: string }[]>()
    const add = (pos: Pos, color: string) => {
      const row = marks.get(pos.line)
      if (row) row.push({ col: pos.col, color })
      else marks.set(pos.line, [{ col: pos.col, color }])
    }
    const { enclosing } = this.theme
    for (const [i, pair] of this.editor.enclosing(enclosing.length).entries()) {
      add(pair.open, enclosing[i])
      add(pair.close, enclosing[i])
    }
    this.enclosingRev = doc.rev
    this.enclosingLine = head.line
    this.enclosingCol = head.col
    this.enclosingCache = marks
    return marks
  }

  // drawMarks draws the selection and search matches under the text.
  private drawMarks(first: number, last: number): void {
    const { editor, theme } = this
    const { doc, query } = editor
    const parts: string[] = []
    const { layout } = this
    const box = (line: number, from: number, to: number, color: string) => {
      const a = layout.place(line, from)
      const b = layout.place(line, to)
      // A selected line break shows as half a cell.
      const end = b.x + (to === Infinity ? metrics.width / 2 : 0)
      for (let row = a.row; row <= b.row; row++) {
        const left = row === a.row ? a.x : 0
        const right = row === b.row ? end : layout.width
        if (right <= left) continue
        parts.push(
          `<div class="cv-mark" style="background:${color};width:${right - left}px;transform:translate(${this.gutterWidth + left}px,${(layout.top(line) + row) * metrics.height}px)"></div>`,
        )
      }
    }
    if (query) {
      for (let line = first; line <= last; line++) {
        query.lastIndex = 0
        for (
          let match = query.exec(doc.lines[line]);
          match;
          match = query.exec(doc.lines[line])
        ) {
          if (match[0])
            box(line, match.index, match.index + match[0].length, theme.match)
          else query.lastIndex++
        }
      }
    }
    const range = editor.selection()
    if (range) {
      for (
        let line = Math.max(first, range.from.line);
        line <= Math.min(last, range.to.line);
        line++
      ) {
        box(
          line,
          line === range.from.line ? range.from.col : 0,
          line === range.to.line ? range.to.col : Infinity,
          theme.selection,
        )
      }
    }
    const html = parts.join('')
    if (this.marks.innerHTML.length || html) this.marks.innerHTML = html
  }

  private drawCursor(x: number, y: number): void {
    const { editor, cursor, theme } = this
    const { head, keymap, doc } = editor
    const { block } = keymap
    const text = doc.lines[head.line]
    const at = `translate(${this.gutterWidth + x}px,${y}px)`
    cursor.style.transform = at
    this.input.style.transform = at
    // A cell at the end of a row has its right edge on that row, not at the start of the next.
    const next = this.layout.place(head.line, head.col + 1).x
    cursor.style.width = block
      ? `${Math.max(metrics.width, next - x)}px`
      : '2px'
    cursor.style.background = block
      ? theme.cursor
      : keymap.mode
        ? theme.cursorInsert
        : theme.foreground
    cursor.style.color = theme.background
    const under =
      block && head.col < text.length
        ? String.fromCodePoint(text.codePointAt(head.col)!)
        : ''
    if (cursor.textContent !== under)
      cursor.textContent = under === '\t' ? '' : under
    this.syncInputReadOnly()

    // A screen reader reads the current line from the input it is focused on.
    if (
      !this.composing &&
      this.input.value !== text &&
      document.activeElement === this.input
    ) {
      this.input.value = text.length < 2000 ? text : ''
      this.input.setSelectionRange(head.col, head.col)
    }
  }

  /** posAt returns the position under a point. */
  posAt(clientX: number, clientY: number): Pos {
    const { layout } = this
    const box = this.text.getBoundingClientRect()
    const at = Math.max(
      0,
      Math.floor(
        (clientY - this.space.getBoundingClientRect().top) / metrics.height,
      ),
    )
    const line = layout.lineAt(at)
    const row = Math.min(at - layout.top(line), layout.rows(line) - 1)
    const x = clientX - box.left
    // A block cursor takes the cell under the point, a bar the nearest edge.
    const slack = this.editor.keymap.block ? 0 : metrics.width / 2
    let low = 0
    let high = this.editor.doc.lines[line].length
    while (low < high) {
      const mid = (low + high + 1) >> 1
      const place = layout.place(line, mid)
      if (place.row < row || (place.row === row && place.x <= x + slack))
        low = mid
      else high = mid - 1
    }
    return { line, col: low }
  }

  private press(event: PointerEvent): void {
    if (event.button !== 0 || event.pointerType === 'touch') {
      if (event.pointerType === 'touch') this.focus()
      return
    }
    // A press on the scrollbar is not a press on the text.
    if (
      event.offsetX > this.scroller.clientWidth &&
      event.target === this.scroller
    )
      return
    event.preventDefault()
    const { editor } = this
    this.focus()
    const start = this.posAt(event.clientX, event.clientY)
    if (event.detail === 2) {
      const text = editor.doc.lines[start.line]
      for (const match of text.matchAll(
        /[\p{L}\p{N}_]+|\s+|[^\p{L}\p{N}_\s]/gu,
      )) {
        if (match.index + match[0].length <= start.col) continue
        editor.anchor = { line: start.line, col: match.index }
        editor.move({
          line: start.line,
          col: match.index + match[0].length - (editor.keymap.block ? 1 : 0),
        })
        return
      }
    }
    editor.anchor = event.shiftKey ? (editor.anchor ?? editor.head) : null
    editor.move(start)
    const drag = (moved: PointerEvent) => {
      const pos = this.posAt(moved.clientX, moved.clientY)
      if (!editor.anchor && (pos.line !== start.line || pos.col !== start.col))
        editor.anchor = start
      editor.move(pos)
    }
    this.scroller.setPointerCapture(event.pointerId)
    this.scroller.addEventListener('pointermove', drag)
    this.scroller.addEventListener(
      'pointerup',
      () => this.scroller.removeEventListener('pointermove', drag),
      { once: true },
    )
  }

  private keydown(event: KeyboardEvent): void {
    if (
      event.defaultPrevented ||
      event.isComposing ||
      this.composing ||
      event.key === 'Process' ||
      event.keyCode === 229
    ) {
      return
    }
    const key = keyName(event)
    if (!this.editor.keymap.key(key)) return
    this.syncInputReadOnly()
    event.preventDefault()
    event.stopPropagation()
  }

  private beforeInput(event: InputEvent): void {
    if (this.composing || event.inputType === 'insertCompositionText') return
    event.preventDefault()
    if (event.inputType === 'insertText' && event.data)
      this.editor.keymap.text(event.data)
    if (event.inputType === 'insertLineBreak') this.editor.keymap.key('Enter')
    if (event.inputType === 'deleteContentBackward')
      this.editor.keymap.key('Backspace')
    if (event.inputType === 'deleteContentForward')
      this.editor.keymap.key('Delete')
  }

  private copy(event: ClipboardEvent): boolean {
    const range = this.editor.selection()
    if (!range) return false
    event.preventDefault()
    event.clipboardData?.setData(
      'text/plain',
      this.editor.doc.slice(range.from, range.to) +
        (this.editor.lines ? '\n' : ''),
    )
    return true
  }

  // warmUp learns the rest of the file's states between frames.
  private warmUp(): void {
    if (this.warm || this.editor.highlighter.done) return
    this.warm = window.setTimeout(() => {
      this.warm = 0
      const { highlighter, doc, page } = this.editor
      const seen = highlighter.stateOf(
        Math.min(doc.lines.length - 1, page.top + page.rows),
      )
      highlighter.advance(doc.lines.length, 4)
      // Repaint only if the screen was drawn from a guess that turned out wrong.
      if (
        highlighter.stateOf(
          Math.min(doc.lines.length - 1, page.top + page.rows),
        ) !== seen
      )
        this.schedule()
      this.warmUp()
    }, 0)
  }
}

let measurer: CanvasRenderingContext2D | null = null

/** measure returns the width of text the cell grid cannot place. */
function measure(text: string, tabSize: number): number {
  measurer ??= document.createElement('canvas').getContext('2d')
  if (measurer) measurer.font = `${metrics.size}px ${metrics.font}`
  let width = 0
  for (const [i, part] of text.split('\t').entries()) {
    if (i)
      width =
        (Math.floor(width / metrics.width / tabSize + 0.001) + 1) *
        tabSize *
        metrics.width
    width += measurer
      ? measurer.measureText(part).width
      : part.length * metrics.width
  }
  return width
}

/** keyName names a key the way keymaps read it: C- control, M- command, A- option, S- shift. */
export function keyName(event: KeyboardEvent): string {
  const { key } = event
  const named = key.length > 1
  return `${event.shiftKey && (named || event.metaKey) ? 'S-' : ''}${event.ctrlKey ? 'C-' : ''}${event.metaKey ? 'M-' : ''}${event.altKey && named ? 'A-' : ''}${event.metaKey ? (named ? key : key.toLowerCase()) : key}`
}

const installed = new Set<Theme>()

/** applyThemeVars sets the --cv-* theme and metric variables on element. */
export function applyThemeVars(
  element: HTMLElement,
  theme: Theme,
  tabSize = defaultTabSize,
): void {
  const vars: Record<string, string> = {
    background: theme.background,
    foreground: theme.foreground,
    current: theme.line,
    'gutter-color': theme.gutter,
    'gutter-current': theme.gutterLine,
    track: theme.track,
    thumb: theme.thumb,
    path: theme.path,
    separator: theme.separator,
    font: metrics.font,
    size: `${metrics.size}px`,
    line: `${metrics.height}px`,
    'tab-size': String(tabSize),
  }
  for (const [name, value] of Object.entries(vars)) {
    element.style.setProperty(`--cv-${name}`, value)
  }
}

/** installTheme writes one rule per token kind, so a row's markup stays short. */
export function installTheme(theme: Theme): void {
  if (typeof document === 'undefined' || installed.has(theme)) return
  installed.add(theme)
  const rules = Object.entries(theme.styles)
    .filter(([kind]) => Number(kind) !== Kind.Text)
    .map(
      ([kind, style]) =>
        `.cv-row .k${kind}{color:${style.color}${style.bold ? ';font-weight:700' : ''}}`,
    )
  for (const [i, color] of theme.depths.entries()) {
    rules.push(`.cv-row .d${i}{color:${color}}`)
  }
  const cssText = rules.join('\n')
  if (
    typeof CSSStyleSheet !== 'undefined' &&
    'adoptedStyleSheets' in document &&
    typeof CSSStyleSheet.prototype.replaceSync === 'function'
  ) {
    const sheet = new CSSStyleSheet()
    sheet.replaceSync(cssText)
    document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet]
    return
  }
  const style = document.createElement('style')
  style.dataset.cvTheme = 'true'
  style.textContent = cssText
  document.head.append(style)
}
