// shortNameLength is the longest file name a dialog's title spells out, about
// two lines of it.
const shortNameLength = 56

// shortNameTail is how much of a longer name's end stays, enough for a
// version and the extension.
const shortNameTail = 20

// shortName cuts a long file name in its middle, so a title keeps the start
// and the extension that tell it from its neighbours.
export function shortName(name: string): string {
  const chars = [...name]
  if (chars.length <= shortNameLength) return name
  const head = chars.slice(0, shortNameLength - shortNameTail - 1).join('')
  return `${head}…${chars.slice(-shortNameTail).join('')}`
}
