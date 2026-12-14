import { describe, expect, it } from 'vitest'

import { FileStatusCode } from '@s4wave/sdk/git/worktree.pb.js'

import { statusCodeToLabel, statusCodeToLetter } from './status-code-utils.js'

describe('statusCodeToLabel', () => {
  it('words each status the letter abbreviates', () => {
    const cases: [FileStatusCode, string, string][] = [
      [FileStatusCode.ADDED, 'A', 'Added'],
      [FileStatusCode.MODIFIED, 'M', 'Modified'],
      [FileStatusCode.DELETED, 'D', 'Deleted'],
      [FileStatusCode.RENAMED, 'R', 'Renamed'],
      [FileStatusCode.COPIED, 'C', 'Copied'],
      [FileStatusCode.UNTRACKED, '?', 'New, not tracked yet'],
      [FileStatusCode.UPDATED_BUT_UNMERGED, 'U', 'Merge conflict'],
    ]
    for (const [code, letter, label] of cases) {
      expect(statusCodeToLetter(code)).toBe(letter)
      expect(statusCodeToLabel(code)).toBe(label)
    }
  })

  it('never shows the enum name', () => {
    expect(statusCodeToLabel(FileStatusCode.UNMODIFIED)).toBe('Unchanged')
  })
})
