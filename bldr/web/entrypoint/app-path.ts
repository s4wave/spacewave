function stripQueryParams(path: string): string {
  const idx = path.indexOf('?')
  if (idx === -1) return path
  return path.slice(0, idx)
}

function stripHashPrefix(path: string): string {
  return path.startsWith('#') ? path.slice(1) : path
}

function decodePath(path: string): string {
  try {
    return decodeURIComponent(path)
  } catch {
    return path
  }
}

function normalizeAppPath(path: string): string {
  const stripped = stripQueryParams(stripHashPrefix(path))
  if (!stripped) return '/'
  const normalized = stripped.startsWith('/') ? stripped : '/' + stripped
  return decodePath(normalized)
}

// setAppPath sends the page to an app path. It keeps the hash at the root
// pathname, except on a page with a query, which stays where it is.
export function setAppPath(path: string): void {
  const normalized = normalizeAppPath(path)
  if (
    window.location.pathname === '/' &&
    !window.location.search &&
    normalizeAppPath(window.location.hash) === normalized
  ) {
    return
  }
  if (window.location.search) {
    window.history.replaceState(
      {},
      '',
      `${window.location.pathname}${window.location.search}#${normalized}`,
    )
    return
  }
  if (window.location.pathname !== '/') {
    window.history.replaceState({}, '', `/#${normalized}`)
    return
  }
  window.location.hash = normalized
}
