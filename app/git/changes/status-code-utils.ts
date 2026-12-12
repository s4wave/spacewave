import { FileStatusCode } from '@s4wave/sdk/git/worktree.pb.js'

// statusCodeToLetter maps a FileStatusCode to a display letter.
export function statusCodeToLetter(code: FileStatusCode): string {
  switch (code) {
    case FileStatusCode.ADDED:
      return 'A'
    case FileStatusCode.MODIFIED:
      return 'M'
    case FileStatusCode.DELETED:
      return 'D'
    case FileStatusCode.RENAMED:
      return 'R'
    case FileStatusCode.COPIED:
      return 'C'
    case FileStatusCode.UNTRACKED:
      return '?'
    case FileStatusCode.UPDATED_BUT_UNMERGED:
      return 'U'
    default:
      return ' '
  }
}

// statusCodeToColor maps a FileStatusCode to a tailwind text color class.
export function statusCodeToColor(code: FileStatusCode): string {
  switch (code) {
    case FileStatusCode.ADDED:
      return 'text-green-400'
    case FileStatusCode.MODIFIED:
      return 'text-yellow-400'
    case FileStatusCode.DELETED:
      return 'text-red-400'
    case FileStatusCode.RENAMED:
      return 'text-blue-400'
    case FileStatusCode.COPIED:
      return 'text-blue-400'
    case FileStatusCode.UNTRACKED:
      return 'text-foreground-alt'
    case FileStatusCode.UPDATED_BUT_UNMERGED:
      return 'text-orange-400'
    default:
      return 'text-foreground-alt'
  }
}
