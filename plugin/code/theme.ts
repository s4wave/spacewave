import { Kind } from './highlight/kind.js'

/** Style is a kind's color and weight. */
export interface Style {
  color: string
  bold?: boolean
}

/** Theme is every color the code view draws. */
export interface Theme {
  background: string
  foreground: string
  line: string
  gutter: string
  gutterLine: string
  selection: string
  match: string
  cursor: string
  cursorInsert: string
  separator: string
  path: string
  track: string
  thumb: string
  styles: Record<Kind, Style>
  /** depths color brackets by nesting and repeat. */
  depths: string[]
  /** enclosing colors the bracket pairs around the cursor, innermost first. */
  enclosing: string[]
}

const red = '#fc618d'
const orange = '#fd9353'
const green = '#7bd88f'
const yellow = '#fce566'
const violet = '#948ae3'
const cyan = '#5ad4e6'
const fg = '#f7f1ff'
const doc = '#8e8d91'

/** spectrum is doom-monokai-spectrum with Spacemacs' cursor and brackets. */
export const spectrum: Theme = {
  background: '#222222',
  foreground: fg,
  line: '#363537',
  gutter: '#525053',
  gutterLine: '#8b888f',
  selection: '#4a484c',
  match: '#5b5430',
  cursor: '#eead0e',
  cursorInsert: '#66cd00',
  separator: '#585659',
  path: yellow,
  track: '#2e2e2e',
  thumb: '#979797',
  depths: [red, orange, green, cyan],
  enclosing: ['#00cd66', '#ff6a6a', '#cd5555', '#8b3a3a'],
  styles: {
    [Kind.Text]: { color: fg },
    [Kind.Keyword]: { color: cyan },
    [Kind.Type]: { color: cyan },
    [Kind.Constant]: { color: violet },
    [Kind.Number]: { color: violet, bold: true },
    [Kind.String]: { color: yellow },
    [Kind.Comment]: { color: '#69676c' },
    [Kind.Doc]: { color: doc },
    [Kind.Function]: { color: green },
    [Kind.Attribute]: { color: red, bold: true },
    [Kind.Escape]: { color: red, bold: true },
    [Kind.Open]: { color: red },
    [Kind.Close]: { color: red },
    [Kind.Heading]: { color: green, bold: true },
    [Kind.Link]: { color: cyan },
    [Kind.Strong]: { color: fg, bold: true },
    [Kind.Tag]: { color: red },
    [Kind.Property]: { color: cyan },
    [Kind.Inserted]: { color: green },
    [Kind.Deleted]: { color: red },
    [Kind.Meta]: { color: doc },
  },
}
