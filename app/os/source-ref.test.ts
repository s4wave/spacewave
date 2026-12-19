import { describe, expect, it } from 'vitest'

import { HashType } from '@go/github.com/s4wave/spacewave/net/hash/hash.pb.js'

import {
  formatSourceRef,
  isCommitSha,
  sourceProblem,
  unixfsPin,
} from './source-ref.js'

describe('source-ref', () => {
  it('pins a Repo only to a full commit SHA', () => {
    expect(isCommitSha('a'.repeat(40))).toBe(true)
    expect(isCommitSha('A'.repeat(40))).toBe(false)
    expect(isCommitSha('abc123')).toBe(false)
    expect(formatSourceRef('git/repo/skiffos', 'f'.repeat(40))).toBe(
      'git/repo/skiffos@' + 'f'.repeat(40),
    )
  })

  it('pins UnixFS to the hex of the encoded root hash', () => {
    const pin = unixfsPin({
      hashType: HashType.HashType_SHA256,
      hash: new Uint8Array([1, 2, 255]),
    })
    expect(pin).toMatch(/^[0-9a-f]+$/)
    expect(pin.endsWith('0102ff')).toBe(true)
  })

  it('explains each bridge refusal', () => {
    const cases: [string, string][] = [
      [
        'authoring bridge: host filesystem paths are forbidden; use a Space World Repo or UnixFS key',
        'hostPath',
      ],
      [
        'source "x": authoring bridge: source reference must include an immutable revision pin',
        'unpinned',
      ],
      [
        'authoring bridge: source revision pin does not match Space World object',
        'pinMismatch',
      ],
      ['authoring bridge: source object not found in Space World', 'notFound'],
      [
        'authoring bridge: source object must be a Git Repo, Git Worktree, or UnixFS directory',
        'unsupported',
      ],
      ['authoring bridge: caller is not authorized for this Space', 'denied'],
      [
        'authoring bridge: write authority is required to modify sources or save drafts',
        'readOnly',
      ],
      ['authoring bridge: source tree contains escaping symlink', 'symlink'],
      ['import skiffos project: configs dir missing', 'notSkiffOS'],
    ]
    for (const [msg, kind] of cases) {
      expect(sourceProblem(new Error(msg)).kind).toBe(kind)
    }
    expect(sourceProblem('boom')).toEqual({ kind: 'other', text: 'boom' })
  })
})
