// MID_TAIL is how much of a value without a path separator is its tail.
const MID_TAIL = 6

// HIDDEN_SCHEME is the one scheme a MiddleEllipsis does not draw, so a web
// URL's head is its host. Every other scheme, http:// included, stays drawn,
// so an insecure or non-web remote never draws the same as a secure one.
const HIDDEN_SCHEME = 'https://'

// hiddenScheme returns the part of value's start a MiddleEllipsis keeps in
// its text but does not draw: "https://" or "".
export function hiddenScheme(value: string): string {
  return value.startsWith(HIDDEN_SCHEME) ? HIDDEN_SCHEME : ''
}

// splitTail returns where value's tail starts: at its last path separator
// before any trailing ones, so a path or URL keeps its last real segment, or
// MID_TAIL characters from its end, so an ID keeps its last six characters.
export function splitTail(value: string): number {
  // Find the last separator before any trailing ones.
  let end = value.length
  while (end > 1 && value[end - 1] === '/') end--
  const slash = value.lastIndexOf('/', end - 1)
  if (slash > 0 && slash < end - 1) return slash
  return Math.max(0, value.length - MID_TAIL)
}
