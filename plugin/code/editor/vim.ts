import { comparePos, type Pos } from '../text/document.js'
import type { Editor, Keymap } from './editor.js'

/** Motion is where a motion lands and how an operator reads it. */
interface Motion {
  to: Pos
  /** from replaces the cursor as the start, for text objects. */
  from?: Pos
  lines?: boolean
  inclusive?: boolean
  /** object marks a text object rather than a motion. */
  object?: boolean
  /** goal keeps the goal column, for j and k. */
  goal?: number
}

/** Register holds yanked or deleted text for one Vim register slot. */
export interface Register {
  text: string
  lines: boolean
}

/** RegisterStore holds Vim registers for one editor or shared across panes. */
export type RegisterStore = Map<string, Register>

/** createRegisterStore creates an empty register store. */
export function createRegisterStore(): RegisterStore {
  return new Map<string, Register>()
}

type Mode = 'normal' | 'insert' | 'replace' | 'visual' | 'visual line' | 'search' | 'command'

/** Shape is the size of a visual selection. */
interface Shape {
  lines: number
  cols: number
  whole: boolean
}

/** Command is a generator that takes one key at each yield, so a command reads top to bottom. */
type Command = Generator<undefined, void, string>

const pairs: Record<string, [string, string]> = {
  '(': ['(', ')'], ')': ['(', ')'], b: ['(', ')'], '[': ['[', ']'], ']': ['[', ']'],
  '{': ['{', '}'], '}': ['{', '}'], B: ['{', '}'], '<': ['<', '>'], '>': ['<', '>'],
}
const space = (c: string | undefined) => c === undefined || c === ' ' || c === '\t'
const wordClass = (c: string | undefined, big: boolean) => (space(c) ? 0 : big || /[\p{L}\p{N}_]/u.test(c!) ? 1 : 2)

/** VimHost gives Vim what lives outside the text. */
export interface VimHost {
  /** command runs an ex command Vim does not know, such as w, and reports whether it did. */
  command?: (line: string) => boolean
  /** indent overrides the indent read from the file. */
  indent?: string
  /** registers injects the register store; each Vim instance creates its own when omitted. */
  registers?: RegisterStore
}

/** vim builds a Vim keymap for an editor. */
export const vim = (editor: Editor, host?: VimHost): Keymap => new Vim(editor, host)

/** createVimKeymap returns a keymap factory configured with a VimHost. */
export function createVimKeymap(host?: VimHost): (editor: Editor) => Keymap {
  return (editor) => new Vim(editor, host)
}

/** Vim is modal editing over an Editor. */
export class Vim implements Keymap {
  private state: Mode = 'normal'
  private command: Command | null = null
  private typed = ''
  private line = ''
  private register = '"'
  private count = 0
  private find: { key: string; char: string } | null = null
  private search: { forward: boolean } = { forward: true }
  private readonly marks = new Map<string, Pos>()
  // keys records the command being typed, and last the one that dot repeats.
  private keys: string[] = []
  private last: { keys: string[]; shape: Shape | null } = { keys: [], shape: null }
  private replaying = 0
  private recording: { name: string; keys: string[] } | null = null
  private readonly macros = new Map<string, string[]>()
  private readonly registers: RegisterStore
  private macro = ''
  private insertCount = 1
  private insertStart: Pos = { line: 0, col: 0 }
  private inserted = ''
  private opened = false
  // shape remembers a visual selection's size so dot can repeat it.
  private shape: Shape | null = null

  constructor(
    private readonly editor: Editor,
    private readonly host: VimHost = {},
  ) {
    this.registers = host.registers ?? createRegisterStore()
  }

  get mode(): string { return this.state }
  get block(): boolean { return this.state !== 'insert' && this.state !== 'search' && this.state !== 'command' }
  get pending(): string {
    if (this.state === 'search') return (this.search.forward ? '/' : '?') + this.line
    return this.state === 'command' ? ':' + this.line : this.typed
  }

  key(key: string): boolean {
    if (key.startsWith('M-') || key.startsWith('S-M-') || /^(Shift|Control|Alt|Meta|CapsLock|Dead|Process)$/.test(key.replace(/^(?:[SCA]-)+/, ''))) return false
    // The input proxy delivers typed text, so an input method can compose it.
    if ((this.state === 'insert' || this.state === 'replace') && [...key].length === 1) return false
    this.press(key === 'C-[' || key === 'C-c' ? 'Escape' : key)
    return true
  }

  text(text: string): void {
    if (this.state === 'insert' || this.state === 'replace') {
      this.recording?.keys.push(...text)
      if (!this.replaying) this.keys.push(...text)
      this.type(text)
      return
    }
    // Text pasted or composed in another mode is typed as keys only one at a time.
    if ([...text].length === 1) this.press(text)
  }

  /** press runs one key, as a person, a macro or dot types it. */
  press(key: string): void {
    this.recording?.keys.push(key)
    if (!this.replaying) this.keys.push(key)
    if (this.state === 'insert' || this.state === 'replace') this.insertKey(key)
    else if (this.state === 'search' || this.state === 'command') this.lineKey(key)
    else this.step(key)
    this.editor.changed()
  }

  /** feed types a string of keys, with names in angle brackets. */
  feed(keys: string[]): void {
    for (const key of keys) {
      if ((this.state === 'insert' || this.state === 'replace') && [...key].length === 1) {
        if (!this.replaying) this.keys.push(key)
        this.type(key)
      } else this.press(key)
    }
  }

  private step(key: string): void {
    if (!this.command) {
      this.command = this.run()
      this.command.next()
      // A change to a selection repeats over text of the same size, not by the
      // motions that made the selection.
      if (this.visual) {
        if (!this.replaying) this.keys = [key]
        const { from, to } = this.editor.selection()!
        this.shape = { lines: to.line - from.line, cols: to.line === from.line ? to.col - from.col : to.col, whole: this.state === 'visual line' }
      }
    }
    if (key === 'Escape') {
      this.command = null
      this.leaveVisual()
      this.finish(false)
      return
    }
    this.typed += key.length === 1 ? key : ''
    if (this.command.next(key).done) {
      this.command = null
      this.typed = ''
      if (this.state === 'normal') this.settle()
      if (!this.inInput()) this.keys = []
    }
  }

  private inInput(): boolean {
    return this.state === 'insert' || this.state === 'replace' || this.state === 'search' || this.state === 'command' || this.visual
  }

  private get visual(): boolean { return this.state === 'visual' || this.state === 'visual line' }

  // finish ends a command. A change becomes what dot repeats.
  private finish(changed: boolean): void {
    if (changed && !this.replaying) this.last = { keys: this.keys, shape: this.shape }
    this.shape = null
    this.command = null
    this.typed = ''
    this.keys = []
    this.count = 0
    this.register = '"'
  }

  // settle keeps a normal-mode cursor on a character.
  private settle(): void {
    const { head, doc, goal } = this.editor
    const max = Math.max(0, doc.lines[head.line].length - 1)
    if (head.col > max) this.editor.move({ line: head.line, col: max }, goal === Infinity)
  }

  private *number(first: string): Generator<undefined, [number, string], string> {
    let key = first
    let digits = ''
    while (/^[1-9]$/.test(key) || (digits && key === '0')) {
      digits += key
      key = yield
    }
    return [Number(digits), key]
  }

  // run reads and runs one command.
  private *run(): Command {
    const { editor } = this
    const { doc } = editor
    this.register = '"'
    let key = yield
    let count = 0
    for (;;) {
      if (key === '"') {
        this.register = yield
        key = yield
        continue
      }
      const [n, next] = yield* this.number(key)
      if (n) count = n
      key = next
      if (key !== '"') break
    }
    this.count = count
    const times = Math.max(1, count)
    const { head } = editor

    // Operators take a motion, a text object, themselves for lines, or the selection.
    const operator = yield* this.operator(key)
    if (operator) {
      if (this.visual) {
        this.operate(operator, this.selected())
        return
      }
      let [again, next] = yield* this.number(yield)
      let force = ''
      if (next === 'v' || next === 'V') { force = next; [again, next] = yield* this.number(yield) }
      this.count = again || count ? Math.max(1, again) * times : 0
      const n = Math.max(1, this.count)
      if (next === 'g') this.pendingG = yield
      const same = operator.length === 2 ? next === operator[1] || (next === 'g' && this.pendingG === operator[1]) : next === operator
      if (same) {
        if (head.line + n > doc.lines.length && n > 1 && head.line === doc.lines.length - 1) return
        this.operate(operator, { from: head, to: { line: Math.min(head.line + n - 1, doc.lines.length - 1), col: head.col }, lines: true })
        return
      }
      const motion = next === 'i' || next === 'a' ? this.object(next === 'a', yield, n) : yield* this.motion(next, n, operator)
      if (!motion) return
      if (force === 'V') motion.lines = true
      else if (force === 'v') { if (motion.lines) { motion.lines = false; motion.inclusive = false } else motion.inclusive = !motion.inclusive }
      this.operate(operator, this.shaped(motion, head, !!force))
      return
    }

    if (this.visual && (key === 'i' || key === 'a')) {
      const object = this.object(key === 'a', yield, times)
      if (!object?.from) return
      if (object.lines) this.state = 'visual line'
      editor.lines = this.state === 'visual line'
      editor.anchor = object.from
      editor.move(object.inclusive || object.lines ? object.to : this.before(object.to))
      return
    }
    const motion = yield* this.motion(key, times, '')
    if (motion) {
      if (motion.goal !== undefined) { editor.move(motion.to, true); editor.goal = motion.goal } else editor.move(motion.to)
      return
    }
    yield* this.action(key, times)
  }

  private *operator(key: string): Generator<undefined, string, string> {
    if ('dcy<>='.includes(key) && key.length === 1) return key
    if (this.visual) {
      const direct: Record<string, string> = { x: 'd', s: 'c', Delete: 'd', '~': 'g~', u: 'gu', U: 'gU' }
      if (direct[key]) return direct[key]
      if ('XDCSRY'.includes(key) && key.length === 1) {
        this.state = 'visual line'
        this.editor.lines = true
        return { X: 'd', D: 'd', C: 'c', S: 'c', R: 'c', Y: 'y' }[key]!
      }
    }
    if (key !== 'g') return ''
    const next = yield
    if ('uU~'.includes(next)) return `g${next}`
    this.pendingG = next
    return ''
  }

  private pendingG = ''

  private *action(key: string, times: number): Command {
    const { editor } = this
    const { doc, head } = editor
    const line = doc.lines[head.line]
    const end = { line: head.line, col: line.length }
    const edits = !editor.readOnly
    switch (key) {
      case 'v': case 'V': {
        const next = key === 'v' ? 'visual' : 'visual line'
        if (this.state === next) this.leaveVisual()
        else { if (!this.visual) editor.anchor = head; this.state = next; editor.lines = key === 'V'; if (!this.replaying && this.keys.length > 1) this.keys = this.keys.slice(-1) }
        return
      }
      case 'o': case 'O':
        if (this.visual) { const { anchor } = editor; editor.anchor = head; editor.move(anchor!); return }
        if (!edits) return
        doc.begin(head)
        this.open(key === 'o')
        this.insert(times, true)
        return
      case 'i': case 'Insert': if (edits) this.insert(times); return
      case 'a': if (edits) { doc.begin(head); editor.move({ line: head.line, col: head.col + (line ? 1 : 0) }); this.insert(times) } return
      case 'I': if (edits) { doc.begin(head); editor.move(this.visual ? editor.selection()!.from : this.indent(head.line)); this.dropVisual(); this.insert(times) } return
      case 'A': if (edits) { doc.begin(head); editor.move(this.visual ? editor.selection()!.to : end); this.dropVisual(); this.insert(times) } return
      case 'R': if (edits) { this.insert(times); this.state = 'replace' } return
      case 'x': case 'Delete': if (line) this.operate('d', { from: head, to: { line: head.line, col: Math.min(line.length, head.col + times) } }); return
      case 'X': if (head.col) this.operate('d', { from: { line: head.line, col: Math.max(0, head.col - times) }, to: head }); return
      case 's': if (line) this.operate('c', { from: head, to: { line: head.line, col: Math.min(line.length, head.col + times) } }); else this.operate('c', { from: head, to: head }); return
      case 'S': this.operate('c', { from: head, to: { line: Math.min(head.line + times - 1, doc.lines.length - 1), col: 0 }, lines: true }); return
      case 'Y': this.operate('y', { from: head, to: { line: Math.min(head.line + times - 1, doc.lines.length - 1), col: head.col }, lines: true }); return
      case 'D': case 'C': {
        if (times > 1 && head.line === doc.lines.length - 1) return
        const to = Math.min(head.line + times - 1, doc.lines.length - 1)
        this.operate(key === 'D' ? 'd' : 'c', { from: head, to: { line: to, col: doc.lines[to].length } })
        return
      }
      case 'r': {
        const char = yield
        if (!edits || char === 'Escape') return
        if (this.visual) {
          const range = editor.selection()!
          const text = doc.slice(range.from, range.to).replace(/[^\n]/gu, char)
          this.leaveVisual()
          this.edit(range.from, () => { doc.replace(range.from, range.to, text) })
          editor.move(range.from)
          return
        }
        if (head.col + times > line.length) return
        this.edit(head, () => {
          if (char === 'Enter') { doc.replace(head, { line: head.line, col: head.col + times }, '\n'); editor.move({ line: head.line + 1, col: 0 }) }
          else { doc.replace(head, { line: head.line, col: head.col + times }, char.repeat(times)); editor.move({ line: head.line, col: head.col + times - 1 }) }
        })
        return
      }
      case '~':
        if (edits && line) this.edit(head, () => {
          const to = Math.min(line.length, head.col + times)
          doc.replace(head, { line: head.line, col: to }, swapCase(line.slice(head.col, to)))
          editor.move({ line: head.line, col: to })
        })
        return
      case 'J': this.join(this.visual ? editor.selection()! : null, times, true); return
      case 'p': case 'P': if (edits) this.put(key === 'P', times); return
      case 'u': case 'C-r': if (edits) for (let i = 0; i < times; i++) { const pos = key === 'u' ? doc.undo() : doc.redo()
          if (!pos) break
          // Undo returns to the column only on the first line it changed.
          const top = Math.min(doc.top, doc.lines.length - 1)
          editor.move(key === 'u' && pos.line === top ? pos : this.indent(top))
        } this.finish(false); return
      case '.': {
        // A new count replaces the one the change was typed with.
        const { shape } = this.last
        let { keys } = this.last
        if (this.count) { let i = 0; while (/^[1-9]$/.test(keys[i]) || (i && keys[i] === '0')) i++; keys = [...String(this.count), ...keys.slice(i)]; this.last.keys = keys }
        this.command = null
        if (!keys.length) return
        if (shape) {
          const line = Math.min(head.line + shape.lines, doc.lines.length - 1)
          editor.anchor = head
          editor.lines = shape.whole
          this.state = shape.whole ? 'visual line' : 'visual'
          editor.move(shape.whole ? { line, col: head.col } : { line, col: Math.max(0, Math.min((shape.lines ? 0 : head.col) + shape.cols, doc.lines[line].length) - 1) })
        }
        this.replaying++
        this.feed(keys)
        this.replaying--
        return
      }
      case '&': return
      case 'm': { const name = yield; this.marks.set(name, head); return }
      case 'q': {
        if (this.recording) { this.recording.keys.pop(); this.macros.set(this.recording.name, this.recording.keys); this.recording = null; return }
        this.recording = { name: yield, keys: [] }
        return
      }
      case '@': {
        const name = yield
        const keys = this.macros.get(name === '@' ? this.macro : name)
        if (name !== '@') this.macro = name
        this.command = null
        this.keys = []
        if (keys && this.replaying < 50) for (let i = 0; i < times; i++) this.feed(keys)
        return
      }
      case '/': case '?': this.search = { forward: key === '/' }; this.searchCount = times; this.line = ''; this.returnTo = this.state; this.state = 'search'; return
      case ':': this.line = ''; this.returnTo = this.state; this.state = 'command'; return
      case 'z': {
        const where = yield
        const { rows } = editor.page
        const at = { t: 0, Enter: 0, z: Math.floor((rows - 1) / 2), '.': Math.floor((rows - 1) / 2), b: rows - 1, '-': rows - 1 }[where]
        if (at !== undefined) editor.scrollTo = Math.max(0, head.line - at)
        return
      }
      case 'C-e': case 'C-y': {
        const top = Math.max(0, editor.page.top + (key === 'C-e' ? times : -times))
        editor.scrollTo = top
        editor.move({ line: Math.max(top, Math.min(head.line, top + editor.page.rows - 1)), col: editor.goal }, true)
        return
      }
      case 'g': {
        const next = this.pendingG
        if (next === 'J') this.join(this.visual ? editor.selection()! : null, times, false)
        if (next === 'v' && this.lastVisual) { editor.anchor = this.lastVisual.anchor; this.state = this.lastVisual.state; editor.lines = this.state === 'visual line'; editor.move(this.lastVisual.head) }
        if (next === 'i' && edits) { editor.move(this.insertStart); this.insert(times) }
      }
    }
  }

  private returnTo: Mode = 'normal'
  private searchCount = 1
  private lastVisual: { anchor: Pos; head: Pos; state: Mode } | null = null

  private *motion(key: string, times: number, operator: string): Generator<undefined, Motion | null, string> {
    const { editor, count } = this
    const { doc, head } = editor
    const { lines } = doc
    const line = lines[head.line]
    const lastLine = lines.length - 1
    const row = (to: number): Motion | null => {
      // A line motion that cannot move at all fails its operator.
      const target = Math.max(0, Math.min(to, lastLine))
      if (target === head.line) return null
      const goal = editor.goal
      return { to: { line: target, col: Math.min(goal, Math.max(0, lines[target].length - 1)) }, lines: true, goal }
    }
    const first = (to: number): Motion => ({ to: this.indent(Math.max(0, Math.min(to, lastLine))), lines: true })
    switch (key) {
      case 'h': case 'ArrowLeft': case 'Backspace': return head.col || !operator ? { to: { line: head.line, col: Math.max(0, head.col - times) } } : null
      case 'l': case 'ArrowRight': case ' ': return { to: { line: head.line, col: Math.min(operator ? line.length : Math.max(0, line.length - (this.visual ? 0 : 1)), head.col + times) } }
      case 'j': case 'ArrowDown': case 'C-n': return row(head.line + times) ?? (operator ? null : { to: head, goal: editor.goal })
      case 'k': case 'ArrowUp': case 'C-p': return row(head.line - times) ?? (operator ? null : { to: head, goal: editor.goal })
      case '+': case 'Enter': return head.line < lastLine ? first(head.line + times) : null
      case '-': return head.line ? first(head.line - times) : null
      case '_': return times === 1 || head.line < lastLine ? first(head.line + times - 1) : null
      case '0': case 'Home': return { to: { line: head.line, col: 0 } }
      case '^': return { to: this.indent(head.line) }
      case '|': return { to: { line: head.line, col: Math.min(times - 1, Math.max(0, line.length - 1)) } }
      case '$': case 'End': {
        const to = head.line + times - 1
        if (to > lastLine) return null
        return { to: { line: to, col: Math.max(0, lines[to].length - 1) }, inclusive: lines[to].length > 0, goal: Infinity }
      }
      case 'G': this.jump(); return first(count ? count - 1 : lastLine)
      case 'w': case 'W': return this.word(times, key === 'W', operator)
      case 'e': case 'E': return this.wordEnd(times, key === 'E')
      case 'b': case 'B': return this.wordBack(times, key === 'B')
      case 'f': case 'F': case 't': case 'T': { this.find = { key, char: yield }; return this.toChar(this.find.key, this.find.char, times, false) }
      case ';': return this.find && this.toChar(this.find.key, this.find.char, times, true)
      case ',': return this.find && this.toChar({ f: 'F', F: 'f', t: 'T', T: 't' }[this.find.key]!, this.find.char, times, true)
      case '{': case '}': return this.paragraph(key === '}', times, operator)
      case '%': return count ? (count > 100 ? null : (this.jump(), first(Math.ceil((count * lines.length) / 100) - 1))) : this.match()
      case 'H': return first(editor.page.top + (count || 1) - 1)
      case 'L': return first(Math.min(lastLine, editor.page.top + editor.page.rows - 1) - (count || 1) + 1)
      case 'M': return first(Math.floor((editor.page.top + Math.min(lastLine, editor.page.top + editor.page.rows - 1)) / 2))
      case '/': case '?': {
        if (!operator) return null
        let text = ''
        for (let next = yield; next !== 'Enter'; next = yield) text = next === 'Backspace' ? text.slice(0, -1) : text + next
        this.search = { forward: key === '/' }
        if (text) editor.query = pattern(text)
        return this.seek(this.search.forward, times)
      }
      case 'n': case 'N': return this.seek(this.search.forward === (key === 'n'), times)
      case '*': case '#': {
        // Without a word at or after the cursor, take the punctuation there.
        const after = (runs: RegExp) => [...line.matchAll(runs)].find((m) => m.index + m[0].length > head.col)
        const name = after(/[\p{L}\p{N}_]+/gu)
        const word = name ?? after(/[^\p{L}\p{N}_\s]+/gu)
        if (!word) return null
        const flags = 'giu'
        editor.query = name ? new RegExp(`(?<![\\p{L}\\p{N}_])${word[0]}(?![\\p{L}\\p{N}_])`, flags) : new RegExp(escapeRegExp(word[0]), flags)
        this.search = { forward: key === '*' }
        if (word.index > head.col || key === '#') editor.head = { line: head.line, col: word.index }
        return this.seek(key === '*', times)
      }
      case 'C-d': case 'C-u': case 'C-f': case 'C-b': case 'PageDown': case 'PageUp': {
        const { rows, top } = editor.page
        const down = key === 'C-d' || key === 'C-f' || key === 'PageDown'
        const by = (key === 'C-d' || key === 'C-u' ? count || Math.floor(rows / 2) : times * Math.max(1, rows - 2)) * (down ? 1 : -1)
        editor.scrollTo = Math.max(0, Math.min(top + by, lastLine))
        return { to: { line: Math.max(0, Math.min(head.line + by, lastLine)), col: editor.goal }, lines: true, goal: editor.goal }
      }
      case "'": case '`': {
        const mark = this.marks.get((yield) === key ? '' : this.lastKey)
        return mark ? (key === '`' ? { to: doc.clamp(mark) } : first(mark.line)) : null
      }
      case 'g': {
        // The operator reader already took the key after g.
        const next = this.pendingG
        if (next === 'g') { this.jump(); return first(count ? count - 1 : 0) }
        if (next === 'e' || next === 'E') return this.wordEndBack(times, next === 'E')
        if (next === '_') { const to = Math.min(lastLine, head.line + times - 1); return { to: { line: to, col: Math.max(0, lines[to].trimEnd().length - 1) }, inclusive: true } }
        if (next === 'j' || next === 'k') return row(head.line + (next === 'j' ? times : -times))
        return null
      }
      default: return null
    }
  }

  private get lastKey(): string { return this.keys.at(-1) ?? '' }
  private jump(): void { this.marks.set('', this.editor.head) }

  // shaped applies Vim's rules for how an operator reads a motion.
  private shaped(motion: Motion, head: Pos, forced: boolean): Motion {
    const { lines } = this.editor.doc
    let [from, to] = [motion.from ?? head, motion.to]
    if (comparePos(from, to) > 0) [from, to] = [to, from]
    let { lines: whole = false, inclusive = false } = motion
    // An exclusive motion that ends at a line's start stops at the line before,
    // and takes whole lines when it began in the indent.
    if (!whole && !inclusive && !forced && to.col === 0 && to.line > from.line) {
      to = { line: to.line - 1, col: lines[to.line - 1].length }
      if (from.col <= /^\s*/.exec(lines[from.line])![0].length && !motion.from) whole = true
      else inclusive = false
    }
    return { from, to: inclusive ? { line: to.line, col: Math.min(to.col + 1, lines[to.line].length) } : to, lines: whole, object: !!motion.from }
  }

  private selected(): Motion {
    const { from, to } = this.editor.selection()!
    const whole = this.state === 'visual line'
    const { lines } = this.editor.doc
    // A selection that reaches past a line's end takes the line break too.
    const over = !whole && this.reach().col >= lines[to.line].length && to.line + 1 < lines.length
    return { from, to: over ? { line: to.line + 1, col: 0 } : to, lines: whole }
  }

  private reach(): Pos {
    const { anchor, head } = this.editor
    return comparePos(anchor!, head) > 0 ? anchor! : head
  }

  private leaveVisual(): void {
    if (!this.visual) return
    const { editor } = this
    this.lastVisual = { anchor: editor.anchor!, head: editor.head, state: this.state }
    this.dropVisual()
    this.settle()
  }

  private dropVisual(): void {
    this.editor.anchor = null
    this.editor.lines = false
    if (this.visual) this.state = 'normal'
  }

  // edit runs a change as one undo step and makes it what dot repeats.
  private edit(cursor: Pos, change: () => void): void {
    if (this.editor.readOnly) return
    this.editor.doc.begin(cursor)
    change()
    this.editor.doc.commit(this.editor.head)
    this.finish(true)
  }

  private operate(operator: string, motion: Motion): void {
    const { editor } = this
    const { doc, head } = editor
    const wasVisual = this.visual
    if (wasVisual) this.leaveVisual()
    const from = motion.from!
    const to = motion.to
    const whole = motion.lines ?? false
    const start: Pos = whole ? { line: from.line, col: 0 } : from
    const end: Pos = whole ? { line: to.line, col: doc.lines[to.line].length } : to
    if ('dcy'.includes(operator)) this.store(doc.slice(start, end) + (whole ? '\n' : ''), whole, operator === 'y')
    if (operator === 'y') {
      editor.move(whole ? (wasVisual || motion.object ? start : { line: from.line, col: from.line === head.line ? head.col : from.col }) : from)
      this.finish(false)
      return
    }
    if (editor.readOnly) return
    if (operator === 'c') {
      doc.begin(whole ? head : from)
      editor.move(whole ? { line: from.line, col: 0 } : from)
      doc.replace(start, end, '')
      editor.move(whole ? { line: from.line, col: 0 } : from)
      this.insert(1)
      return
    }
    // A case change on whole lines puts the cursor at the first, within its indent.
    const cased = whole && !wasVisual && !motion.object
      ? { line: from.line, col: from.line === to.line ? Math.min(head.col, this.indent(from.line).col) : head.col } : start
    // Undo returns to where the change began.
    this.edit(!whole ? from : operator[0] === 'g' && from.line === head.line ? cased : head, () => {
      if (operator === 'd') {
        if (!whole) { doc.replace(from, to, ''); editor.move(from); return }
        // Take the line break after the lines, or before them at the file's end.
        if (to.line + 1 < doc.lines.length) doc.replace(start, { line: to.line + 1, col: 0 }, '')
        else if (from.line > 0) doc.replace({ line: from.line - 1, col: doc.lines[from.line - 1].length }, end, '')
        else doc.replace(start, end, '')
        editor.move(this.indent(Math.min(from.line, doc.lines.length - 1)))
        return
      }
      if (operator[0] === 'g') {
        const text = doc.slice(start, end)
        doc.replace(start, end, operator === 'gu' ? text.toLowerCase() : operator === 'gU' ? text.toUpperCase() : swapCase(text))
        editor.move(cased)
        return
      }
      // Shift whole lines by one indent.
      const indent = this.host.indent ?? shiftWidth(doc.lines)
      for (let line = from.line; line <= to.line; line++) {
        const text = doc.lines[line]
        const lead = /^[ \t]*/.exec(text)![0]
        if (operator === '>' && text) doc.replace({ line, col: 0 }, { line, col: 0 }, indent)
        if (operator === '<') doc.replace({ line, col: 0 }, { line, col: lead.startsWith('\t') ? 1 : Math.min(lead.length, indent === '\t' ? 4 : indent.length) }, '')
      }
      editor.move(this.indent(from.line))
    })
  }

  private store(text: string, lines: boolean, yank: boolean): void {
    const value = { text, lines }
    const name = this.register
    if (name === '_') return
    if (/^[A-Z]$/.test(name)) {
      const before = this.registers.get(name.toLowerCase())
      this.registers.set(name.toLowerCase(), before ? { text: before.text + (lines && !before.lines ? '\n' : '') + text, lines: before.lines || lines } : value)
    } else this.registers.set(name, value)
    this.registers.set('"', value)
    if (yank && name === '"') this.registers.set('0', value)
    if (name === '+' || name === '*') void navigator.clipboard?.writeText(text).catch(() => {})
  }

  private put(before: boolean, times: number): void {
    const { editor } = this
    const { doc, head } = editor
    const value = this.registers.get(this.register.toLowerCase())
    // Putting nothing over a selection still deletes it.
    if (!value) { if (this.visual) this.operate('d', this.selected()); else this.finish(true); return }
    const text = value.text.repeat(times)
    if (this.visual) {
      const motion = this.selected()
      const saved = value
      this.operate('d', motion)
      const at = editor.head
      if (saved.lines) { doc.replace({ line: at.line, col: 0 }, { line: at.line, col: 0 }, text); editor.move(this.indent(at.line)) } else doc.replace(motion.from!, motion.from!, text)
      return
    }
    this.edit(head, () => {
      if (value.lines) {
        const body = text.slice(0, -1)
        if (before) { doc.replace({ line: head.line, col: 0 }, { line: head.line, col: 0 }, body + '\n'); editor.move(this.indent(head.line)) }
        else { const end = { line: head.line, col: doc.lines[head.line].length }; doc.replace(end, end, '\n' + body); editor.move(this.indent(head.line + 1)) }
        return
      }
      const at = { line: head.line, col: before || !doc.lines[head.line] ? head.col : head.col + 1 }
      const end = doc.replace(at, at, text)
      editor.move(text.includes('\n') ? at : this.before(end))
    })
  }

  private join(range: { from: Pos; to: Pos } | null, times: number, spaces: boolean): void {
    const { editor } = this
    const { doc, head } = editor
    const from = range ? range.from.line : head.line
    let n = range ? range.to.line - range.from.line : Math.max(1, times - 1)
    this.leaveVisual()
    if (from + 1 >= doc.lines.length || (!range && times > 1 && from + n >= doc.lines.length && from + 1 >= doc.lines.length)) return
    n = Math.max(1, Math.min(n, doc.lines.length - 1 - from))
    this.edit(head, () => {
      let at = 0
      for (let i = 0; i < n; i++) {
        const line = doc.lines[from]
        const next = doc.lines[from + 1]
        const lead = spaces ? /^[ \t]*/.exec(next)![0].length : 0
        const rest = next.slice(lead)
        const glue = !spaces || !rest || !line || /[ \t]$/.test(line) || rest[0] === ')' ? '' : ' '
        at = line.length
        doc.replace({ line: from, col: line.length }, { line: from + 1, col: lead }, glue)
        if (spaces && !glue && /[ \t]$/.test(line) && rest) at = line.length
      }
      editor.move({ line: from, col: at })
    })
  }

  // open adds an empty line for o and O.
  private open(below: boolean): void {
    const { editor } = this
    const { doc, head } = editor
    const at = below ? { line: head.line, col: doc.lines[head.line].length } : { line: head.line, col: 0 }
    doc.replace(at, at, '\n')
    editor.move({ line: below ? head.line + 1 : head.line, col: 0 })
  }

  private insert(times: number, opened = false): void {
    this.editor.doc.begin(this.editor.head)
    this.state = 'insert'
    this.insertCount = times
    this.inserted = ''
    this.opened = opened
    this.insertStart = this.editor.head
  }

  private type(text: string): void {
    const { editor } = this
    const { doc, head } = editor
    this.inserted += text
    const over = this.state === 'replace' && !text.includes('\n') ? Math.min(doc.lines[head.line].length, head.col + text.length) : head.col
    editor.move(doc.replace(head, { line: head.line, col: over }, text))
  }

  private insertKey(key: string): void {
    const { editor } = this
    const { doc, head } = editor
    switch (key) {
      case 'Escape': {
        const text = this.inserted
        if (text || this.opened) for (let i = 1; i < this.insertCount; i++) {
          if (this.opened) { const end = { line: editor.head.line, col: doc.lines[editor.head.line].length }; doc.replace(end, end, '\n'); editor.move({ line: end.line + 1, col: 0 }) }
          this.type(text)
        }
        this.state = 'normal'
        const at = editor.head
        this.insertStart = at
        editor.move({ line: at.line, col: Math.max(0, at.col - 1) })
        doc.commit(editor.head)
        this.finish(true)
        return
      }
      case 'Enter': case 'C-j': case 'C-m': this.type('\n'); return
      case 'Tab': this.type(shiftWidth(doc.lines) === '\t' ? '\t' : '    '.slice(head.col % 4)); return
      case 'Backspace': case 'C-h': case 'C-w': case 'C-u': case 'Delete': {
        const line = doc.lines[head.line]
        if (key === 'Delete') { if (head.col < line.length) doc.replace(head, { line: head.line, col: head.col + 1 }, ''); return }
        let from: Pos = head.col ? { line: head.line, col: head.col - 1 } : head.line ? { line: head.line - 1, col: doc.lines[head.line - 1].length } : head
        if (key === 'C-u' && head.col) from = { line: head.line, col: 0 }
        if (key === 'C-w' && head.col) from = { line: head.line, col: /(?:[\p{L}\p{N}_]+|[^\p{L}\p{N}_\s]+|)\s*$/u.exec(line.slice(0, head.col))!.index }
        this.inserted = this.inserted.slice(0, -1)
        doc.replace(from, head, '')
        editor.move(from)
        return
      }
      case 'ArrowLeft': editor.move({ line: head.line, col: head.col - 1 }); return
      case 'ArrowRight': editor.move({ line: head.line, col: head.col + 1 }); return
      case 'ArrowUp': case 'ArrowDown': editor.move({ line: head.line + (key === 'ArrowUp' ? -1 : 1), col: editor.goal }, true)
    }
  }

  // lineKey edits the search or command line.
  private lineKey(key: string): void {
    const { editor } = this
    const search = this.state === 'search'
    if (key === 'Escape' || (key === 'Backspace' && !this.line)) { this.state = this.returnTo; this.finish(false); return }
    if (key === 'Backspace') this.line = this.line.slice(0, -1)
    else if (key === 'C-u') this.line = ''
    else if (key === 'Enter') {
      this.state = this.returnTo
      if (search) {
        if (this.line) editor.query = pattern(this.line)
        const found = this.seek(this.search.forward, this.searchCount)
        if (found) editor.move(found.to)
      } else this.ex(this.line)
      this.finish(false)
      return
    } else if ([...key].length === 1) this.line += key
    if (search && this.line) editor.query = pattern(this.line)
  }

  private ex(line: string): void {
    const { editor } = this
    const { doc } = editor
    if (/^\d+$/.test(line)) { this.jump(); editor.move(this.indent(Math.min(Number(line), doc.lines.length) - 1)); return }
    if (line === 'noh' || line === 'nohlsearch') { editor.query = null; return }
    const swap = parseSubstitute(line)
    if (!swap) { this.host.command?.(line); return }
    const find = pattern(swap.find)
    const { flags } = swap
    const regex = new RegExp(find.source, `${flags.includes('g') ? 'g' : ''}${flags.includes('i') || find.ignoreCase ? 'i' : ''}u`)
    const into = swap.replace.replace(/\$/g, '$$$$').replace(/(?<!\\)&/g, '$&').replace(/\\(\d)/g, '$$$1').replace(/\\([/&\\])/g, '$1')
    const [a, b] =
      swap.range === '%'
        ? [0, doc.lines.length - 1]
        : swap.fromLine !== undefined && swap.toLine !== undefined
          ? [swap.fromLine - 1, swap.toLine - 1]
          : [editor.head.line, editor.head.line]
    let last = -1
    this.edit(editor.head, () => {
      for (let i = Math.max(0, a); i <= Math.min(b, doc.lines.length - 1); i++) {
        const text = doc.lines[i].replace(regex, into)
        if (text === doc.lines[i]) continue
        doc.replace({ line: i, col: 0 }, { line: i, col: doc.lines[i].length }, text)
        last = i
      }
      if (last >= 0) editor.move(this.indent(last))
    })
  }

  private seek(forward: boolean, times: number): Motion | null {
    const { editor } = this
    const { doc, query, head } = editor
    if (!query) return null
    this.jump()
    let at = head
    for (let i = 0; i < times; i++) {
      const found = searchFrom(doc.lines, query, at, forward)
      if (!found) return null
      at = found
    }
    return { to: at }
  }

  private indent(line: number): Pos {
    const text = this.editor.doc.lines[line]
    const lead = /^[ \t]*/.exec(text)![0].length
    return { line, col: Math.min(lead, Math.max(0, text.length - 1)) }
  }

  private before(pos: Pos): Pos {
    if (pos.col) return { line: pos.line, col: pos.col - 1 }
    if (!pos.line) return pos
    return { line: pos.line - 1, col: Math.max(0, this.editor.doc.lines[pos.line - 1].length - 1) }
  }

  private word(times: number, big: boolean, operator: string): Motion | null {
    const { doc, head } = this.editor
    const { lines } = doc
    let { line, col } = head
    // cw on a word changes to its end, not to the next word.
    if (operator === 'c' && wordClass(lines[line][col], big)) {
      const text = lines[line]
      const kind = wordClass(text[col], big)
      while (col + 1 < text.length && wordClass(text[col + 1], big) === kind) col++
      if (times > 1) { const end = this.wordEnd(times - 1, big, { line, col }); return end }
      return { to: { line, col }, inclusive: true }
    }
    for (let i = 0; i < times; i++) {
      const text = lines[line]
      const kind = wordClass(text[col], big)
      if (kind) while (col < text.length && wordClass(text[col], big) === kind) col++
      for (;;) {
        while (col < lines[line].length && space(lines[line][col])) col++
        if (col < lines[line].length) break
        // The last word of an operator stops at its line's end.
        if (operator && i === times - 1 && line >= head.line) {
          const start = i === 0 ? head : null
          if (line === head.line || !start) return { to: { line, col: lines[line].length } }
        }
        if (line + 1 >= lines.length) return { to: { line, col: operator ? lines[line].length : Math.max(0, lines[line].length - 1) } }
        line++
        col = 0
        if (!lines[line].length) break
      }
    }
    return { to: { line, col } }
  }

  private wordEnd(times: number, big: boolean, start?: Pos): Motion | null {
    const { lines } = this.editor.doc
    let { line, col } = start ?? this.editor.head
    for (let i = 0; i < times; i++) {
      col++
      while (col >= lines[line].length || space(lines[line][col])) {
        if (col < lines[line].length) { col++; continue }
        if (line + 1 >= lines.length) return { to: { line, col: Math.max(0, lines[line].length - 1) }, inclusive: true }
        line++
        col = 0
      }
      const kind = wordClass(lines[line][col], big)
      while (col + 1 < lines[line].length && wordClass(lines[line][col + 1], big) === kind) col++
    }
    return { to: { line, col }, inclusive: true }
  }

  private wordBack(times: number, big: boolean): Motion | null {
    const { lines } = this.editor.doc
    let { line, col } = this.editor.head
    if (!line && !col) return null
    for (let i = 0; i < times; i++) {
      col--
      while (col < 0 || space(lines[line][col])) {
        if (col >= 0) { col--; continue }
        if (!line) return { to: { line: 0, col: 0 } }
        line--
        col = lines[line].length - 1
        if (!lines[line].length) { col = 0; break }
      }
      const kind = wordClass(lines[line][col], big)
      while (kind && col > 0 && wordClass(lines[line][col - 1], big) === kind) col--
    }
    return { to: { line, col } }
  }

  private wordEndBack(times: number, big: boolean): Motion | null {
    const { lines } = this.editor.doc
    let { line, col } = this.editor.head
    for (let i = 0; i < times; i++) {
      const kind = wordClass(lines[line][col], big)
      if (kind) while (col >= 0 && wordClass(lines[line][col], big) === kind) col--
      else col--
      while (col < 0 || space(lines[line][col])) {
        if (col >= 0) { col--; continue }
        if (!line) return { to: { line: 0, col: 0 }, inclusive: true }
        line--
        col = lines[line].length - 1
        if (!lines[line].length) { col = 0; break }
      }
    }
    return { to: { line, col }, inclusive: true }
  }

  private toChar(key: string, char: string, times: number, again: boolean): Motion | null {
    const { doc, head } = this.editor
    const text = doc.lines[head.line]
    const forward = key === 'f' || key === 't'
    const till = key === 't' || key === 'T'
    let col = head.col
    // Repeating t steps past the character it stopped before.
    if (again && till && times === 1 && text[col + (forward ? 1 : -1)] === char) col += forward ? 1 : -1
    for (let i = 0; i < times; i++) {
      col = forward ? text.indexOf(char, col + 1) : col ? text.lastIndexOf(char, col - 1) : -1
      if (col < 0) return null
    }
    return { to: { line: head.line, col: till ? col + (forward ? -1 : 1) : col }, inclusive: forward }
  }

  private paragraph(forward: boolean, times: number, operator: string): Motion | null {
    const { doc, head } = this.editor
    const { lines } = doc
    let line = head.line
    const step = forward ? 1 : -1
    const last = lines.length - 1
    if (forward ? line === last && head.col >= lines[last].length - 1 : line === 0 && head.col === 0) return null
    for (let i = 0; i < times; i++) {
      while (line >= 0 && line <= last && !lines[line]) line += step
      while (line >= 0 && line <= last && lines[line]) line += step
      if (line < 0) { if (i < times - 1) return null; return { to: { line: 0, col: 0 } } }
      if (line > last) { if (i < times - 1) return null; return { to: { line: last, col: operator ? lines[last].length : Math.max(0, lines[last].length - 1) } } }
    }
    this.jump()
    return { to: { line, col: 0 } }
  }

  private match(): Motion | null {
    const { doc, head } = this.editor
    const text = doc.lines[head.line]
    const offset = text.slice(head.col).search(/[()[\]{}]/)
    if (offset < 0) return null
    const col = head.col + offset
    const [open, close] = pairs[text[col]]
    const to = text[col] === open ? this.unmatched({ line: head.line, col: col + 1 }, open, close, 1) : this.unmatched({ line: head.line, col }, open, close, -1)
    if (to) this.jump()
    return to && { to, inclusive: true }
  }

  // unmatched finds the bracket that closes or opens the text at a position.
  private unmatched(from: Pos, open: string, close: string, step: 1 | -1): Pos | null {
    const { lines } = this.editor.doc
    let depth = 0
    for (let line = from.line; line >= 0 && line < lines.length; line += step) {
      const text = lines[line]
      for (let col = line === from.line ? (step > 0 ? from.col : from.col - 1) : step > 0 ? 0 : text.length - 1; col >= 0 && col < text.length; col += step) {
        const c = text[col]
        if (c === (step > 0 ? open : close)) depth++
        else if (c === (step > 0 ? close : open) && depth-- === 0) return { line, col }
      }
    }
    return null
  }

  private nextChar(from: Pos, char: string): Pos | null {
    const { lines } = this.editor.doc
    for (let line = from.line; line < lines.length; line++) {
      const col = lines[line].indexOf(char, line === from.line ? from.col : 0)
      if (col >= 0) return { line, col }
    }
    return null
  }

  private object(around: boolean, key: string, times: number): Motion | null {
    const { doc, head } = this.editor
    const { lines } = doc
    const text = lines[head.line]
    if (key === 'w' || key === 'W') {
      const big = key === 'W'
      let [from, to] = [head.col, head.col]
      const kind = wordClass(text[from], big)
      while (from > 0 && wordClass(text[from - 1], big) === kind) from--
      // Around space takes the space and the next word, even on a later line.
      if (around && !kind) { const end = this.wordEnd(times, big, { line: head.line, col: Math.max(head.col - 1, text.length ? head.col : -1) }); return end && { from: { line: head.line, col: from }, to: { line: end.to.line, col: end.to.col + 1 } } }
      const run = () => { const k = wordClass(text[to], big); while (to < text.length && wordClass(text[to], big) === k) to++ }
      for (let i = 0; i < times; i++) { if (i && to >= text.length) return null; run(); if (around && (kind === 0 || to < text.length)) { if (kind === 0) { if (to >= text.length) return null; run() } else if (space(text[to])) run() } }
      // Around the last word takes the space before it instead.
      if (around && kind && !space(text[to - 1])) { let lead = from; while (lead > 0 && space(text[lead - 1])) lead--; if (lead > 0) from = lead }
      return { from: { line: head.line, col: from }, to: { line: head.line, col: to } }
    }
    if (key === '"' || key === "'" || key === '`') {
      const quotes: number[] = []
      for (let i = 0; i < text.length; i++) { if (text[i] === '\\') i++; else if (text[i] === key) quotes.push(i) }
      for (let i = 0; i + 1 < quotes.length; i += 2) {
        let [from, to] = [quotes[i], quotes[i + 1]]
        if (to < head.col) continue
        if (!around) return { from: { line: head.line, col: from + 1 }, to: { line: head.line, col: to } }
        to++
        const after = to
        while (to < text.length && space(text[to])) to++
        if (to === after) while (from > 0 && space(text[from - 1])) from--
        return { from: { line: head.line, col: from }, to: { line: head.line, col: to } }
      }
      return null
    }
    const pair = pairs[key]
    if (pair) {
      let open: Pos | null = text[head.col] === pair[0] ? head : this.unmatched(head, pair[0], pair[1], -1)
      // Outside any pair, take the next one, as Vim 9.1 does.
      open ??= this.nextChar(head, pair[0])
      for (let i = 1; open && i < times; i++) open = this.unmatched(open, pair[0], pair[1], -1)
      const close = open && this.unmatched({ line: open.line, col: open.col + 1 }, pair[0], pair[1], 1)
      if (!open || !close) return null
      if (around) return { from: open, to: { line: close.line, col: close.col + 1 }, inclusive: false }
      let from: Pos = { line: open.line, col: open.col + 1 }
      let to: Pos = close
      // Inside a block that opens at its line's end is the lines between.
      if (from.col >= lines[from.line].length && from.line < close.line) {
        from = { line: from.line + 1, col: 0 }
        if (/^\s*$/.test(lines[close.line].slice(0, close.col))) return close.line - 1 >= from.line ? { from, to: { line: close.line - 1, col: 0 }, lines: true } : null
      }
      if (comparePos(from, to) === 0) return { from, to }
      if (to.col === 0) to = { line: to.line - 1, col: lines[to.line - 1].length }
      return { from, to }
    }
    if (key === 'p') {
      const blank = (i: number) => !lines[i].trim()
      let [from, to] = [head.line, head.line]
      const kind = blank(from)
      while (from > 0 && blank(from - 1) === kind) from--
      const run = () => { const k = blank(to); while (to + 1 < lines.length && blank(to + 1) === k) to++ }
      for (let i = 0; i < times; i++) {
        if (i) { if (to + 1 >= lines.length) return null; to++ }
        run()
        if (!around) continue
        if (to + 1 < lines.length) { to++; run() } else if (kind) return null
        else { if (i === 0) while (from > 0 && blank(from - 1)) from--; if (from === head.line && !blank(from)) { /* one paragraph and no blank lines */ } }
      }
      return { from: { line: from, col: 0 }, to: { line: to, col: 0 }, lines: true }
    }
    return null
  }
}

const swapCase = (text: string) => text.replace(/\p{L}/gu, (c) => (c === c.toLowerCase() ? c.toUpperCase() : c.toLowerCase()))

/** shiftWidth returns the indent a file uses. */
function shiftWidth(lines: string[]): string {
  for (let i = 0; i < Math.min(lines.length, 500); i++) {
    if (lines[i].startsWith('\t')) return '\t'
    const lead = /^ +(?=\S)/.exec(lines[i])
    if (lead) return lead[0].length % 4 ? '  ' : '    '
  }
  return '    '
}

interface SubstituteCommand {
  range: string
  fromLine?: number
  toLine?: number
  find: string
  replace: string
  flags: string
}

// parseSubstitute parses an ex :s/find/replace/flags command in a single linear scan.
function parseSubstitute(line: string): SubstituteCommand | null {
  // Parse an optional line range (%, '<,'>, or N,M) before the s/ command.
  const prefix = /^(%|'<,'>|(\d+),(\d+))?s\//.exec(line)
  if (!prefix) return null

  // Scan the find pattern until the first unescaped slash delimiter.
  const findStart = prefix[0].length
  const findEnd = scanUntilSlash(line, findStart)
  if (findEnd < 0) return null

  // Scan the replacement until an optional closing slash and validate trailing flags.
  const replaceStart = findEnd + 1
  const replaceEnd = scanUntilSlash(line, replaceStart)
  const replace =
    replaceEnd < 0
      ? line.slice(replaceStart)
      : line.slice(replaceStart, replaceEnd)
  const flags = replaceEnd < 0 ? '' : line.slice(replaceEnd + 1)
  if (flags && !/^[gi]*$/.test(flags)) return null

  return {
    range: prefix[1] ?? '',
    fromLine: prefix[2] ? Number(prefix[2]) : undefined,
    toLine: prefix[3] ? Number(prefix[3]) : undefined,
    find: line.slice(findStart, findEnd),
    replace,
    flags,
  }
}

// scanUntilSlash returns the index of the next unescaped slash at or after start, or -1.
function scanUntilSlash(line: string, start: number): number {
  for (let i = start; i < line.length; i++) {
    const ch = line[i]
    if (ch === '/') return i
    if (ch === '\\' && i + 1 < line.length) i++
  }
  return -1
}

/** pattern turns a Vim search into a RegExp. Lower case matches either case. */
function pattern(line: string): RegExp {
  const flags = `gu${/[A-Z]/.test(line) ? '' : 'i'}`
  // In a Vim pattern these are plain until a backslash makes them special.
  let source = ''
  for (let i = 0; i < line.length; i++) {
    const c = line[i]
    if (c === '\\' && i + 1 < line.length) {
      const next = line[++i]
      source += { '<': '(?<![\\p{L}\\p{N}_])(?=[\\p{L}\\p{N}_])', '>': '(?<=[\\p{L}\\p{N}_])(?![\\p{L}\\p{N}_])', '(': '(', ')': ')', '|': '|', '+': '+', '?': '?', '=': '?', '{': '{', '}': '}', s: '\\s', S: '\\S', d: '\\d', w: '\\w', W: '\\W', n: '\\n', t: '\\t' }[next] ?? escapeRegExp(next)
    } else source += '(){}+?|'.includes(c) ? `\\${c}` : c
  }
  try { return new RegExp(source, flags) } catch { return new RegExp(escapeRegExp(line), flags) }
}

const escapeRegExp = (text: string) => text.replace(/[\\^$.*+?()[\]{}|/-]/g, (c) => (c === '-' ? '-' : `\\${c}`))

/** searchFrom finds the next match past a position, wrapping around the file. */
function searchFrom(lines: string[], query: RegExp, from: Pos, forward: boolean): Pos | null {
  for (let i = 0; i <= lines.length; i++) {
    const line = (((from.line + (forward ? i : -i)) % lines.length) + lines.length) % lines.length
    let best = -1
    for (const match of lines[line].matchAll(query)) {
      const at = match.index
      if (i === 0 && (forward ? at <= from.col : at >= from.col)) { if (forward) continue; break }
      best = at
      if (forward) break
    }
    if (best >= 0) return { line, col: best }
  }
  return null
}
