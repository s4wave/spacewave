import { Kind } from '../kind.js'
import type { GrammarSpec } from '../language.js'
import { blockOpen, close, comments, double, doubleMode, hashLine, number, open, quoted, single, singleMode, slashLine, word } from './shared.js'

export const json: GrammarSpec = {
  id: 'json',
  names: ['jsonc', 'json5', 'map', 'lock'],
  words: { Constant: 'true false null' },
  modes: {
    root: {
      rules: [
        { match: /"(?:\\.|[^"\\])*"(?=\s*:)/, kind: Kind.Property },
        double, { match: /-?\b\d[\d.eE+-]*/, kind: Kind.Number },
        slashLine, blockOpen, word, open, close,
      ],
    },
    double: doubleMode, ...comments,
  },
}

export const yaml: GrammarSpec = {
  id: 'yaml',
  names: ['yml'],
  modes: {
    root: {
      rules: [
        { match: /(?<=^|\s)#.*/, kind: Kind.Comment },
        { match: /^---.*|^\.\.\.$/, kind: Kind.Meta },
        // A block scalar holds every line indented past its key.
        { match: /(?<=^(\s*(?:- +)*)(?:[^\s#][^#]*:\s+)?(?:[!&]\S+\s+)?)[|>][+-]?\d?[+-]?(?=\s*(?:#.*)?$)/, kind: Kind.Text, until: true, enter: 'scalar' },
        { match: /^\s*-(?=\s)|\s-(?=\s)/, kind: Kind.Text },
        { match: /[\w./$@][\w./$@ -]*(?=\s*:(?:\s|$))/, kind: Kind.Property },
        { match: /[&*!][\w!/.-]+/, kind: Kind.Attribute },
        double, { match: /(?<=^|[\s[{,])'/, kind: Kind.String, enter: 'single' },
        { match: /(?<=:\s+|- +|[[,]\s*)-?\d[\d._]*(?=\s*(?:$|[,\]}#]))/, kind: Kind.Number },
        { match: /(?<=[:\-,[]\s+|\[)(?:true|false|null|yes|no|on|off)(?=\s*(?:$|[,\]}#]))/, kind: Kind.Constant },
        { match: /[^\s#:,[\]{}"']+/, kind: Kind.Text }, open, close,
      ],
    },
    scalar: { rules: [], end: (key) => new RegExp(`^(?! {${key.length + 1}}|\\s*$)`) },
    double: quoted(/"/), single: quoted(/'/),
  },
}

export const toml: GrammarSpec = {
  id: 'toml',
  names: ['ini', 'conf', 'cfg', 'gitconfig', 'editorconfig', 'properties'],
  words: { Constant: 'true false', Keyword: 'CONSTANT CONSTANTS SPECIFICATION INVARIANT INVARIANTS PROPERTY PROPERTIES INIT NEXT SYMMETRY CONSTRAINT CHECK_DEADLOCK VIEW' },
  modes: {
    root: {
      rules: [
        hashLine, { match: /^\s*;.*|\\\*.*/, kind: Kind.Comment },
        { match: /^\s*\[\[?[^\]]*\]\]?/, kind: Kind.Heading },
        { match: /^\s*[\w."-]+(?=\s*=)/, kind: Kind.Property },
        { match: /"""/, kind: Kind.String, enter: 'block' }, double, single, number, word, open, close,
      ],
    },
    block: quoted(/"""/), double: doubleMode, single: singleMode,
  },
}

// htmlComment matches HTML5 comments across lines, ending at --> or --!>.
const htmlComment = {
  kind: Kind.Comment,
  rules: [{ match: /--!?>/, kind: Kind.Comment, pop: true }],
}

export const html: GrammarSpec = {
  id: 'html',
  names: ['htm', 'xml', 'svg', 'vue', 'plist'],
  modes: {
    root: {
      rules: [
        { match: /<!--/, kind: Kind.Comment, enter: 'comment' },
        { match: /<[!?][^>]*>/, kind: Kind.Meta },
        { match: /<(?=script\b)/, kind: Kind.Text, enter: 'scriptTag' },
        { match: /<(?=style\b)/, kind: Kind.Text, enter: 'styleTag' },
        { match: /<\/?/, kind: Kind.Text, enter: 'tag' },
        { match: /&#?\w+;/, kind: Kind.Escape },
      ],
    },
    comment: htmlComment,
    tag: {
      rules: [
        { match: /(?<=<\/?)[A-Za-z][\w.:-]*/, kind: Kind.Tag },
        { match: /[A-Za-z_@:][\w.:@-]*/, kind: Kind.Property },
        double, single, { match: /\/?>/, kind: Kind.Text, pop: true },
      ],
    },
    scriptTag: {
      rules: [
        { match: /(?<=<)script/, kind: Kind.Tag }, { match: /[\w:-]+/, kind: Kind.Property }, double, single,
        { match: /(>)/, kind: Kind.Text, until: true, pop: true, enter: 'script' },
      ],
    },
    styleTag: {
      rules: [
        { match: /(?<=<)style/, kind: Kind.Tag }, { match: /[\w:-]+/, kind: Kind.Property }, double, single,
        { match: /(>)/, kind: Kind.Text, until: true, pop: true, enter: 'style' },
      ],
    },
    script: { rules: [], kind: Kind.Tag, embed: () => 'typescript', end: () => /<\/script>/ },
    style: { rules: [], kind: Kind.Tag, embed: () => 'css', end: () => /<\/style>/ },
    double: quoted(/"/), single: quoted(/'/),
  },
}

export const markdown: GrammarSpec = {
  id: 'markdown',
  names: ['md', 'mdx'],
  modes: {
    root: {
      rules: [
        { match: /^\s*```+\s*([\w+-]*).*/, kind: Kind.Meta, until: true, enter: 'fence' },
        { match: /^#{1,6}\s.*/, kind: Kind.Heading },
        { match: /^\s*(?:[-*+]|\d+\.)(?=\s)/, kind: Kind.Keyword },
        { match: /^\s*>/, kind: Kind.Comment },
        { match: /`[^`]+`/, kind: Kind.String },
        { match: /!?\[[^\]]*\]\([^)]*\)|<https?:[^>]*>|https?:\/\/[^\s)]+/, kind: Kind.Link },
        { match: /\*\*[^*]+\*\*|__[^_]+__/, kind: Kind.Strong },
        { match: /<!--/, kind: Kind.Comment, enter: 'comment' },
      ],
    },
    comment: htmlComment,
    fence: { rules: [], kind: Kind.Meta, embed: (lang) => lang, end: () => /^\s*```+\s*$/ },
  },
}

export const org: GrammarSpec = {
  id: 'org',
  names: [],
  modes: {
    root: {
      rules: [
        { match: /^\s*#\+(?:begin_src|BEGIN_SRC)\s+([\w+-]+).*/, kind: Kind.Meta, until: true, enter: 'src' },
        { match: /^\*+\s.*/, kind: Kind.Heading },
        { match: /^\s*#\+\w+:?/, kind: Kind.Meta }, { match: /^\s*#\s.*/, kind: Kind.Comment },
        { match: /^\s*:[\w-]+:/, kind: Kind.Property },
        { match: /^\s*(?:[-+]|\d+[.)])(?=\s)/, kind: Kind.Keyword },
        { match: /\[\[[^\]]+\](?:\[[^\]]*\])?\]|https?:\/\/[^\s\])]+/, kind: Kind.Link },
        { match: /(?<=^|[\s('"-])([=~])[^\s=~](?:[^=~]*[^\s=~])?[=~](?=$|[\s.,;:!?)'"-])/, kind: Kind.String },
        { match: /(?<=^|\s)\*[^\s*][^*]*\*(?=$|[\s.,;:!?)])/, kind: Kind.Strong },
        { match: /[[<]\d{4}-\d\d-\d\d[^\]>]*[\]>]/, kind: Kind.Number },
      ],
    },
    src: { rules: [], kind: Kind.Meta, embed: (lang) => lang, end: () => /^\s*#\+(?:end_src|END_SRC)/ },
  },
}

export const diff: GrammarSpec = {
  id: 'diff',
  names: ['patch'],
  modes: {
    root: {
      rules: [
        { match: /^(?:diff|index|---|\+\+\+|new file|deleted file|similarity|rename).*/, kind: Kind.Meta },
        { match: /^@@.*?@@/, kind: Kind.Number },
        { match: /^\+.*/, kind: Kind.Inserted }, { match: /^-.*/, kind: Kind.Deleted },
      ],
    },
  },
}

export const tla: GrammarSpec = {
  id: 'tla',
  names: ['tlaplus'],
  words: {
    Keyword:
      'ASSUME BY CASE CHOOSE CONSTANT CONSTANTS DOMAIN ELSE ENABLED EXCEPT EXTENDS IF IN INSTANCE LET LOCAL MODULE OTHER RECURSIVE SF_ SUBSET THEN THEOREM UNCHANGED UNION VARIABLE VARIABLES WF_ WITH',
    Constant: 'TRUE FALSE',
    Type: 'BOOLEAN STRING Nat Int Seq',
  },
  modes: {
    root: {
      rules: [
        { match: /\\\*.*/, kind: Kind.Comment }, { match: /\(\*/, kind: Kind.Comment, enter: 'comment' },
        { match: /^-{4,}|^={4,}|-{4,}$/, kind: Kind.Meta }, { match: /\\[A-Za-z]+/, kind: Kind.Keyword },
        { match: /^\s*[A-Z]\w*(?=(?:\([^)]*\))?\s*==)/, kind: Kind.Function }, double, number, word, open, close,
      ],
    },
    comment: { kind: Kind.Comment, rules: [{ match: /\*\)/, kind: Kind.Comment, pop: true }] },
    double: doubleMode,
  },
}
