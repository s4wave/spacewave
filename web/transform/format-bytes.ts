// formatBytes formats a byte count as a human-readable string.
export function formatBytes(bytes: bigint | number): string {
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let size = typeof bytes === 'bigint' ? Number(bytes) : bytes
  let idx = 0
  while (size >= 1024 && idx < units.length - 1) {
    size /= 1024
    idx++
  }
  if (idx === 0) return `${size} ${units[idx]}`
  return `${size.toFixed(1)} ${units[idx]}`
}
