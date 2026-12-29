import { Kind } from '../kind.js'
import type { GrammarSpec, Mode, Rule } from '../language.js'

// Rule fragments that several languages share.

export const open: Rule = { match: /[([{]/, kind: Kind.Open }
export const close: Rule = { match: /[)\]}]/, kind: Kind.Close }
export const word: Rule = { match: /[A-Za-z_$][\w$]*/ }
export const number: Rule = {
  match: /\b(?:0[xX][\da-fA-F_]+|0[bB][01_]+|0[oO][0-7_]+|\d[\d_]*(?:\.\d[\d_]*)?(?:[eE][+-]?\d+)?)\w*/,
  kind: Kind.Number,
}
export const slashDoc: Rule = { match: /\/\/\/.*/, kind: Kind.Doc }
export const slashLine: Rule = { match: /\/\/.*/, kind: Kind.Comment }
export const hashLine: Rule = { match: /#.*/, kind: Kind.Comment }
export const blockDoc: Rule = { match: /\/\*\*(?!\/)/, kind: Kind.Doc, enter: 'blockDoc' }
export const blockOpen: Rule = { match: /\/\*/, kind: Kind.Comment, enter: 'blockComment' }

export const blockComment: Mode = {
  kind: Kind.Comment,
  rules: [{ match: /\*\//, kind: Kind.Comment, pop: true }],
}
export const blockDocMode: Mode = {
  kind: Kind.Doc,
  rules: [{ match: /\*\//, kind: Kind.Doc, pop: true }],
}
export const comments = { blockComment, blockDoc: blockDocMode }

export const escape: Rule = {
  match: /\\(?:u\{[\da-fA-F]*\}|u[\da-fA-F]{4}|x[\da-fA-F]{2}|.)/,
  kind: Kind.Escape,
}

/** quoted returns a string mode that a delimiter ends. */
export function quoted(end: RegExp, options: { line?: boolean; rules?: Rule[] } = {}): Mode {
  return {
    kind: Kind.String,
    line: options.line,
    rules: [escape, ...(options.rules ?? []), { match: end, kind: Kind.String, pop: true }],
  }
}

export const double: Rule = { match: /"/, kind: Kind.String, enter: 'double' }
export const single: Rule = { match: /'/, kind: Kind.String, enter: 'single' }
export const doubleMode = quoted(/"/, { line: true })
export const singleMode = quoted(/'/, { line: true })

const isUpper = (code: number) => code >= 65 && code <= 90

/** called classifies a name as a function when a call follows it. */
export function called(_name: string, text: string, _start: number, end: number): Kind {
  return text.charCodeAt(end) === 40 ? Kind.Function : Kind.Text
}

/** typed returns a classifier: a capital name is a type where before or after says so. */
export function typed(before: RegExp, after: RegExp): NonNullable<GrammarSpec['ident']> {
  return (name, text, start, end) => {
    if (text.charCodeAt(end) === 40) return Kind.Function
    if (!isUpper(name.charCodeAt(0))) return Kind.Text
    after.lastIndex = end
    return after.test(text) || before.test(text.slice(Math.max(0, start - 80), start)) ? Kind.Type : Kind.Text
  }
}
