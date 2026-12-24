// safeProtocols are the URL schemes a link in shared content may use.
const safeProtocols: ReadonlySet<string> = new Set([
  'http:',
  'https:',
  'mailto:',
  'tel:',
])

// relativeBase resolves a relative URL so the URL parser can classify it. The
// invalid top-level domain never names a real host.
const relativeBase = 'https://safe-href.invalid'

// safeHref returns url if it is a relative URL or uses a known-safe scheme,
// otherwise '#'. Guards against javascript:/data:/vbscript: URL XSS when
// rendering a URL that another person may have written, such as one from
// frontmatter, an author registry or hydration JSON. YAML can also produce a
// value that is not a string, which is not a URL.
//
// The URL constructor decides the scheme of the exact string returned, so the
// decision is the browser's own. A URL that starts with two slashes names
// another host without a scheme, and the browser reads a backslash as a slash,
// so those are not relative URLs and return '#'.
export function safeHref(url: unknown): string {
  if (typeof url !== 'string') return '#'
  const trimmed = normalizeUrlInput(url)
  if (!trimmed || /^(?:\\|\/[\\/])/.test(trimmed)) return '#'
  let parsed: URL
  try {
    parsed = new URL(trimmed, relativeBase)
  } catch {
    return '#'
  }
  return safeProtocols.has(parsed.protocol) ? trimmed : '#'
}

// normalizeUrlInput strips every leading and trailing character that is a C0
// control or whitespace, in any order, and removes the ASCII tabs and newlines
// the URL parser ignores (e.g. "java\tscript:" is parsed as "javascript:").
// Stripping both kinds together keeps one from hiding the other: the URL
// parser strips only controls and the ASCII space.
function normalizeUrlInput(url: string): string {
  let start = 0
  let end = url.length
  while (start < end && isPadding(url, start)) start++
  while (end > start && isPadding(url, end - 1)) end--
  return url.slice(start, end).replace(/[\t\n\r]/g, '')
}

// isPadding reports whether the character at index is a C0 control or
// whitespace.
function isPadding(url: string, index: number): boolean {
  return url.charCodeAt(index) <= 0x20 || /\s/.test(url.charAt(index))
}
