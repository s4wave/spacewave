import { Kind } from '../kind.js'
import type { GrammarSpec, Mode, Rule } from '../language.js'
import {
  blockDoc, blockOpen, called, close, comments, double, doubleMode, escape, hashLine, number, open,
  quoted, single, singleMode, slashDoc, slashLine, typed, word,
} from './shared.js'

const template: Mode = quoted(/`/, { rules: [{ match: /\$\{/, kind: Kind.Open, enter: 'hole' }] })
const regexBefore = '(?<=(?:^|[=(,:;!&|?{}\\[]|=>|\\breturn)\\s*)'

const scriptRules: Rule[] = [
  slashLine, blockDoc, blockOpen, double, single,
  { match: /`/, kind: Kind.String, enter: 'template' },
  { match: new RegExp(`${regexBefore}/(?![/*])(?:\\\\.|\\[(?:\\\\.|[^\\]\\\\])*\\]|[^/\\\\\\[])+/[a-z]*`), kind: Kind.String },
  { match: /@[A-Za-z_][\w.]*/, kind: Kind.Attribute },
  { match: /(?<=\.)[a-z]\w*(?=\()/, kind: Kind.Function },
  { match: /(?<=\.)[a-z]\w*/, kind: Kind.Text },
  // These words are names when a value, colon or closer follows them.
  { match: /\b(?:type|from|of|get|set|as|is|abstract|declare|namespace|module|override|global|out|using|asserts|satisfies|default|delete|number|string|object|symbol|any)(?=\??\s*[:=,)]|\?\.)(?<!:\s*\w+)(?<!\bexport \w+)(?<![<|&]\s*\w+)/, kind: Kind.Text },
  { match: /<\/?(?=[A-Za-z][\w.:-]*(?:\s|\/?>|$))(?<=(?:^|[\s(>{}])<\/?)/, kind: Kind.Text, enter: 'tag' },
  number, word,
]

export const typescript: GrammarSpec = {
  id: 'typescript',
  names: ['ts', 'tsx', 'js', 'jsx', 'mjs', 'cjs', 'mts', 'cts', 'javascript'],
  words: {
    Keyword:
      'abstract as asserts async await break case catch class const continue debugger declare default delete do else enum export extends finally for from function get global if implements import in infer instanceof interface is keyof let namespace new of out override private protected public readonly return satisfies set static super switch this throw try type typeof unique using var while with yield',
    Type: 'any bigint boolean never number object string symbol unknown void',
    Constant: 'true false null undefined NaN Infinity',
  },
  ident: typed(/(?:[:<|&]|\b(?:new|extends|implements|class|interface|type|enum|as|satisfies|keyof|is|instanceof))\s*(?:readonly\s+)?(?:\w+\.)*$/, /\s*<[A-Z]/y),
  modes: {
    root: { rules: [...scriptRules, open, close] },
    hole: {
      rules: [
        ...scriptRules,
        { match: /\{/, kind: Kind.Open, enter: 'hole' },
        { match: /\}/, kind: Kind.Close, pop: true },
        open, close,
      ],
    },
    tag: {
      rules: [
        { match: /(?<=<\/?)[A-Za-z][\w.:-]*/, kind: Kind.Tag },
        { match: /[A-Za-z_][\w:-]*(?==)/, kind: Kind.Property },
        { match: /[A-Za-z_][\w:-]*/, kind: Kind.Property },
        double, single,
        { match: /\{/, kind: Kind.Open, enter: 'hole' },
        { match: /\/?>/, kind: Kind.Text, pop: true },
        slashLine, blockOpen,
        { match: /[();]/, kind: Kind.Text, pop: true },
      ],
    },
    template, double: doubleMode, single: singleMode, ...comments,
  },
}

export const go: GrammarSpec = {
  id: 'go',
  names: ['golang'],
  words: {
    Keyword:
      'break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var',
    Type: 'any bool byte comparable complex64 complex128 error float32 float64 int int8 int16 int32 int64 rune string uint uint8 uint16 uint32 uint64 uintptr',
    Constant: 'true false nil iota',
  },
  ident: typed(/(?:[*\]&]|\btype\s|\bmap\[|\bchan\s|[\w)]\s)(?:[a-z]\w*\.)?$/, /\{/y),
  modes: {
    root: {
      rules: [
        slashLine, blockOpen, double,
        { match: /`/, kind: Kind.String, enter: 'raw' },
        { match: /'(?:\\(?:x[\da-fA-F]{2}|u[\da-fA-F]{4}|U[\da-fA-F]{8}|[0-7]{3}|.)|[^\\'])'/, kind: Kind.String },
        number, word, open, close,
      ],
    },
    raw: { kind: Kind.String, rules: [{ match: /`/, kind: Kind.String, pop: true }] },
    double: doubleMode, ...comments,
  },
}

export const rust: GrammarSpec = {
  id: 'rust',
  names: ['rs'],
  words: {
    Keyword:
      'as async await break const continue crate dyn else enum extern fn for if impl in let loop match mod move mut pub ref return static struct super trait type union unsafe use where while',
    Type: 'bool char f32 f64 i8 i16 i32 i64 i128 isize str u8 u16 u32 u64 u128 usize',
    Constant: 'true false self Self',
  },
  ident: (name, text, start, end) => (/^[A-Z][a-z\d]|^[A-Z]$/.test(name) ? Kind.Type : called(name, text, start, end)),
  enters: { fn: 'name' },
  modes: {
    name: { line: true, rules: [{ match: /\w+/, kind: Kind.Function, pop: true }, { match: /(?=[([])/, kind: Kind.Text, pop: true }] },
    root: {
      rules: [
        slashDoc, { match: /\/\/!.*/, kind: Kind.Doc }, slashLine, blockDoc, blockOpen,
        { match: /#!?\[/, kind: Kind.Attribute, enter: 'attribute' },
        { match: /\bb?r(?=#*")/, kind: Kind.String, enter: 'rawOpen' },
        { match: /b?"/, kind: Kind.String, enter: 'string' },
        { match: /b?'(?:\\(?:u\{[\da-fA-F]*\}|x[\da-fA-F]{2}|.)|[^\\'])'/, kind: Kind.String },
        { match: /'[a-z_]\w*/, kind: Kind.Text },
        { match: /[a-z_]\w*!(?=[([{\s])/, kind: Kind.Function },
        number, word, open, close,
      ],
    },
    attribute: { kind: Kind.Attribute, rules: [{ match: /"(?:\\.|[^"\\])*"/, kind: Kind.String }, { match: /\]/, kind: Kind.Attribute, pop: true }] },
    string: quoted(/"/),
    rawOpen: { rules: [{ match: /(#*)"/, kind: Kind.String, until: true, pop: true, enter: 'raw' }] },
    raw: { kind: Kind.String, rules: [], end: (hashes) => new RegExp(`"${hashes}`) },
    ...comments,
  },
}

export const cpp: GrammarSpec = {
  id: 'cpp',
  names: ['c', 'h', 'cc', 'hpp', 'cxx', 'c++', 'm', 'mm'],
  words: {
    Keyword:
      'alignas alignof asm auto break case catch class const constexpr consteval constinit const_cast continue co_await co_return co_yield decltype default delete do dynamic_cast else enum explicit export extern final for friend goto if import inline module mutable namespace new noexcept operator override private protected public register reinterpret_cast requires return sizeof static static_assert static_cast struct switch template this thread_local throw try typedef typeid typename union using virtual volatile while',
    Type: 'bool char char8_t char16_t char32_t double float int long short signed unsigned void wchar_t size_t ssize_t int8_t int16_t int32_t int64_t uint8_t uint16_t uint32_t uint64_t uintptr_t intptr_t',
    Constant: 'true false nullptr NULL',
  },
  ident: typed(/(?:\b(?:class|struct|enum|union|typename|new|const)\s+|<)(?:\w+::)*$/, /\s*[*&]*\s+[*&]*[a-z_]\w*\s*[;=,){(]|::/y),
  modes: {
    root: {
      rules: [
        slashDoc, slashLine, blockDoc, blockOpen,
        { match: /^\s*#\s*include\b/, kind: Kind.Attribute, enter: 'include' },
        { match: /^\s*#\s*\w+/, kind: Kind.Attribute },
        double,
        { match: /'(?:\\(?:x[\da-fA-F]+|[0-7]{1,3}|.)|[^\\'])'/, kind: Kind.String },
        number, word, open, close,
      ],
    },
    include: { line: true, rules: [{ match: /<[^>]*>|"[^"]*"/, kind: Kind.String, pop: true }] },
    double: doubleMode, ...comments,
  },
}

export const proto: GrammarSpec = {
  id: 'proto',
  names: ['protobuf', 'proto3'],
  words: {
    Keyword:
      'enum extend extensions import map max message oneof option optional package public repeated required reserved returns rpc service stream syntax to weak edition',
    Type: 'bool bytes double fixed32 fixed64 float int32 int64 sfixed32 sfixed64 sint32 sint64 string uint32 uint64',
    Constant: 'true false',
  },
  enters: { rpc: 'name' },
  ident: (name, text, _start, end) => (/^[A-Z]/.test(name) && !/^\s*=/.test(text.slice(end)) ? Kind.Type : Kind.Text),
  modes: {
    name: { line: true, rules: [{ match: /\w+/, kind: Kind.Function, pop: true }] },
    root: { rules: [slashLine, blockOpen, double, single, number, word, open, close] },
    double: doubleMode, single: singleMode, ...comments,
  },
}

export const css: GrammarSpec = {
  id: 'css',
  names: ['scss', 'less'],
  modes: {
    root: {
      rules: [
        blockOpen, double, single,
        { match: /@[\w-]+/, kind: Kind.Keyword },
        { match: /--[\w-]+/, kind: Kind.Property },
        { match: /[\w-]+(?=\s*:\s)/, kind: Kind.Property },
        { match: /#[\da-fA-F]{3,8}\b/, kind: Kind.Number },
        { match: /[.#&][\w-]+/, kind: Kind.Type },
        { match: /::?[a-z][\w-]*/, kind: Kind.Attribute },
        { match: /-?\b\d*\.?\d+(?:%|[a-z]+)?/, kind: Kind.Number },
        { match: /[a-zA-Z-]+(?=\()/, kind: Kind.Function },
        { match: /[a-zA-Z][\w-]*/, kind: Kind.Text },
        open, close,
      ],
    },
    double: doubleMode, single: singleMode, ...comments,
  },
}

export const sql: GrammarSpec = {
  id: 'sql',
  names: ['mysql', 'sqlite', 'postgres'],
  ident: (name) =>
    /^(?:add|all|alter|and|as|asc|begin|between|by|case|check|column|commit|constraint|create|cross|database|default|delete|desc|distinct|drop|else|end|exists|explain|foreign|from|full|group|having|if|in|index|inner|insert|into|is|join|key|left|like|limit|not|offset|on|or|order|outer|primary|references|replace|returning|right|rollback|select|set|table|then|to|transaction|trigger|union|unique|update|using|values|view|when|where|with)$/i.test(name)
      ? Kind.Keyword
      : /^(?:bigint|blob|boolean|char|date|datetime|decimal|double|float|int|integer|json|numeric|real|serial|smallint|text|time|timestamp|uuid|varchar)$/i.test(name)
        ? Kind.Type
        : /^(?:null|true|false)$/i.test(name) ? Kind.Constant : Kind.Text,
  modes: {
    root: {
      rules: [
        { match: /--.*/, kind: Kind.Comment }, blockOpen,
        { match: /'/, kind: Kind.String, enter: 'text' }, double, number, word, open, close,
      ],
    },
    text: { kind: Kind.String, rules: [{ match: /''/, kind: Kind.Escape }, { match: /'/, kind: Kind.String, pop: true }] },
    double: doubleMode, ...comments,
  },
}

const fHole: Rule[] = [{ match: /\{\{|\}\}/, kind: Kind.String }, { match: /\{/, kind: Kind.Open, enter: 'hole' }]

export const python: GrammarSpec = {
  id: 'python',
  names: ['py', 'pyi', 'star', 'starlark', 'bzl'],
  words: {
    Keyword:
      'and as assert async await break case class continue def del elif else except finally for from global if import in is lambda load match nonlocal not or pass raise return try while with yield',
    Type: 'bool bytes dict float frozenset int list object set str tuple type',
    Constant: 'True False None self cls',
  },
  enters: { def: 'name', class: 'className' },
  ident: () => Kind.Text,
  modes: {
    root: {
      rules: [
        hashLine,
        { match: /\b(?:[rR]?[fF][rR]?)"(?!"")/, kind: Kind.String, enter: 'fDouble' },
        { match: /\b(?:[rR]?[fF][rR]?)'(?!'')/, kind: Kind.String, enter: 'fSingle' },
        { match: /[rRbBfFuU]{0,2}"""/, kind: Kind.String, enter: 'docDouble' },
        { match: /[rRbBfFuU]{0,2}'''/, kind: Kind.String, enter: 'docSingle' },
        { match: /[rRbBfFuU]{0,2}"/, kind: Kind.String, enter: 'double' },
        { match: /[rRbBfFuU]{0,2}'/, kind: Kind.String, enter: 'single' },
        { match: /^\s*@[\w.]+/, kind: Kind.Attribute },
        number, word, open, close,
      ],
    },
    name: { line: true, rules: [{ match: /\w+/, kind: Kind.Function, pop: true }] },
    className: { line: true, rules: [{ match: /\w+/, kind: Kind.Type, pop: true }] },
    fDouble: quoted(/"/, { line: true, rules: fHole }), fSingle: quoted(/'/, { line: true, rules: fHole }),
    hole: { line: true, rules: [number, word, { match: /[([{]/, kind: Kind.Open }, { match: /[)\]]/, kind: Kind.Close }, { match: /\}/, kind: Kind.Close, pop: true }, single, double] },
    docDouble: quoted(/"""/), docSingle: quoted(/'''/),
    double: doubleMode, single: singleMode,
  },
}

const shellRules: Rule[] = [
    { match: /(?<=^|\s)#.*/, kind: Kind.Comment },
    { match: /\\./, kind: Kind.Escape },
    { match: /<<-?\s*(?=['"]?\w)/, kind: Kind.Text, enter: 'heredocName' },
    { match: /\$\(/, kind: Kind.Open },
    { match: /^\s*[\w-]+(?=\s*\(\))/, kind: Kind.Function },
    { match: /\$(?:\{[^}]*\}|\w+|[@#?*!$-])/, kind: Kind.Constant },
    { match: /"/, kind: Kind.String, enter: 'double' },
    { match: /\$?'/, kind: Kind.String, enter: 'single' },
    { match: /\b[A-Za-z_]\w*(?==)/, kind: Kind.Property },
      { match: /[A-Za-z_][\w./-]*/ },
  number,
]

export const shell: GrammarSpec = {
  id: 'shell',
  names: ['sh', 'bash', 'zsh', 'console', 'dockerfile'],
  words: {
    Keyword:
      'case do done elif else esac exit export fi for function if in local readonly return select set shift source then trap unset until while eval exec declare',
    Constant: 'true false',
  },
  modes: {
    sub: { rules: [{ match: /\(/, kind: Kind.Open, enter: 'sub' }, { match: /\)/, kind: Kind.Close, pop: true }, ...shellRules] },
    root: {
      rules: [
        ...shellRules, open, close,
      ],
    },
    double: quoted(/"/, { rules: [{ match: /\$\((?!\()/, kind: Kind.Open, enter: 'sub' }, { match: /\$(?:\{[^}]*\}|\w+|[@#?*!$-])/, kind: Kind.Constant }] }),
    single: { kind: Kind.String, rules: [{ match: /'/, kind: Kind.String, pop: true }] },
    heredocName: { rules: [{ match: /['"]?(\w+)['"]?.*/, kind: Kind.Constant, until: true, pop: true, enter: 'heredoc' }] },
    heredoc: { kind: Kind.String, rules: [], end: (name) => new RegExp(`^\\s*${name}$`) },
  },
}

export { escape }
