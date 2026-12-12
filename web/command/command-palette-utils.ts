// formatKeybindingHint joins a command's shortcuts, already written for this
// platform, into the one hint a menu row or palette row shows.
export function formatKeybindingHint(bindings: string[]): string {
  return [...new Set(bindings)].join(' / ')
}
