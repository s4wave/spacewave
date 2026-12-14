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

// statusCodeToLabel words a FileStatusCode for the owner, so the letter
// beside a file reads as a word on hover and to a screen reader.
export function statusCodeToLabel(code: FileStatusCode): string {
  switch (code) {
    case FileStatusCode.ADDED:
      return 'Added'
    case FileStatusCode.MODIFIED:
      return 'Modified'
    case FileStatusCode.DELETED:
      return 'Deleted'
    case FileStatusCode.RENAMED:
      return 'Renamed'
    case FileStatusCode.COPIED:
      return 'Copied'
    case FileStatusCode.UNTRACKED:
      return 'New, not tracked yet'
    case FileStatusCode.UPDATED_BUT_UNMERGED:
      return 'Merge conflict'
    default:
      return 'Unchanged'
  }
}

// statusCodeToColor maps a FileStatusCode to a text color class from the
// status tokens. An added or deleted file takes the diff viewer's addition and
// deletion colors, and an unmerged file takes the warning color because it
// blocks the commit. A modified, renamed or copied file is the ordinary row
// and stays neutral, and an untracked file is dimmer because Git does not
// follow it yet. The letter carries the status. The color only marks the rows
// to look at.
export function statusCodeToColor(code: FileStatusCode): string {
  switch (code) {
    case FileStatusCode.ADDED:
      return 'text-success'
    case FileStatusCode.DELETED:
      return 'text-destructive'
    case FileStatusCode.UPDATED_BUT_UNMERGED:
      return 'text-warning'
    case FileStatusCode.MODIFIED:
    case FileStatusCode.RENAMED:
    case FileStatusCode.COPIED:
      return 'text-foreground'
    default:
      return 'text-foreground-alt'
  }
}
