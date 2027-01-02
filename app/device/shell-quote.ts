// quoteShellArg quotes value as a single POSIX shell word without letting
// backslashes, quotes, or command substitutions escape the argument.
export function quoteShellArg(value: string): string {
  if (/^[a-zA-Z0-9_./:@%+=,-]+$/.test(value)) return value
  return `'${value.replaceAll("'", "'\"'\"'")}'`
}
