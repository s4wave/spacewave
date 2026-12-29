import { Kind } from '../kind.js'
import type { GrammarSpec, Rule } from '../language.js'
import { close, number, open, quoted, slashDoc, slashLine } from './shared.js'

const interpolation: Rule[] = [
  { match: /\$\$/, kind: Kind.String },
  { match: /\$(?:\{[^}\n]*\}|[A-Za-z_]\w*)/, kind: Kind.Text },
]

/** blood matches blood-mode.el, the Emacs mode the reference shows. */
export const blood: GrammarSpec = {
  id: 'blood',
  names: [],
  words: {
    Keyword:
      'const else ensures for move mut namespace priv provide recur region requires fn let if match while loop break continue return struct enum test try',
    Type: 'u8 u16 u32 u64 i8 i16 i32 i64 f16 f32 f64 bool str buf simd',
    Constant: 'true false self Self',
  },
  enters: { fn: 'fnName', namespace: 'path', let: 'binding' },
  ident: (name) =>
    /^[A-Z][A-Z0-9_]+$/.test(name) ? Kind.Constant : /^[A-Z]/.test(name) ? Kind.Type : Kind.Text,
  modes: {
    root: {
      rules: [
        slashDoc,
        slashLine,
        { match: /@[A-Za-z_][\w.]*/, kind: Kind.Attribute },
        { match: /\br(?=#*")/, kind: Kind.String, enter: 'rawOpen' },
        { match: /\br#[A-Za-z_]\w*/, kind: Kind.Text },
        { match: /"""\s*$/, kind: Kind.String, enter: 'block' },
        { match: /"/, kind: Kind.String, enter: 'string' },
        { match: /'(?:\\(?:u\{[\da-fA-F]*\}|x[\da-fA-F]*|.)|[^\\'\n])'/, kind: Kind.String },
        // A contextual word is a keyword when an operand or block follows it.
        {
          match:
            /(?<![.\w])(?:as|assert|bundle|catch|comptime|defer|dyn|errdefer|extern|fail|fails|fork|from|impl|in|intrinsic|is|layer|linear|needs|pub|scope|service|static|trait|type|union|unsafe|view|where|yield)(?=[ \t]+[\w@({."'!<[-]|<|[ \t]*$)/,
          kind: Kind.Keyword,
        },
        { match: /\.(?:let|if|for|match|move|test|try|loop|region)\b/, kind: Kind.Text },
        number,
        { match: /[A-Za-z_]\w*/ },
        open,
        close,
      ],
    },
    fnName: {
      line: true,
      rules: [
        { match: /(?:r#)?[A-Za-z_]\w*(?=\.)/ },
        { match: /(?:r#)?[A-Za-z_]\w*/, kind: Kind.Function, pop: true },
        { match: /(?=[^\s.\w])/, kind: Kind.Text, pop: true },
      ],
    },
    binding: {
      line: true,
      rules: [
        { match: /\bmut\b/, kind: Kind.Keyword, pop: true },
        { match: /(?:r#)?[A-Za-z_]\w*/, kind: Kind.Text, pop: true },
        { match: /(?=[^\s\w])/, kind: Kind.Text, pop: true },
      ],
    },
    path: { line: true, rules: [{ match: /[\w.]+/, kind: Kind.Constant, pop: true }] },
    string: quoted(/"/, { rules: interpolation }),
    block: quoted(/"""/, { rules: interpolation }),
    rawOpen: { rules: [{ match: /(#*)"/, kind: Kind.String, until: true, pop: true, enter: 'raw' }] },
    raw: { kind: Kind.String, rules: [], end: (hashes) => new RegExp(`"${hashes}`) },
  },
}
