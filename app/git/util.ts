// formatRelativeTime formats a Unix timestamp as the time since it, or as its
// date once a week has passed.
export function formatRelativeTime(timestamp: bigint | undefined): string {
  if (!timestamp) return ''
  const seconds = Number(timestamp)
  const now = Math.floor(Date.now() / 1000)
  const diff = now - seconds
  if (diff < 60) return 'just now'
  if (diff < 3600) return `${Math.floor(diff / 60)}m ago`
  if (diff < 86400) return `${Math.floor(diff / 3600)}h ago`
  if (diff < 604800) return `${Math.floor(diff / 86400)}d ago`
  return new Date(seconds * 1000).toLocaleDateString()
}

// gitViewerMinWidth is the narrowest pane, in CSS pixels, a Git viewer draws
// its toolbar and body in. The bars wrap down to it, so a phone-width pane
// browses the repository; a narrower one shows the viewer's narrow state.
export const gitViewerMinWidth = 320
