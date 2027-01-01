import { describe, expect, it } from 'vitest'

import { diffLines, mergeText, moveIndex } from './line-merge.js'

describe('mergeText', () => {
  it.each([
    ['both append', 'a\n', 'a\nmine\n', 'a\ntheirs\n', 'a\nmine\ntheirs\n'],
    [
      'an edited last line and a line appended after it',
      'a\nb',
      'a\nb!',
      'a\nb\ntheirs',
      'a\nb!\ntheirs',
    ],
    [
      'changes far apart',
      '1\n2\n3\n4\n5',
      'one\n2\n3\n4\n5',
      '1\n2\n3\n4\nfive',
      'one\n2\n3\n4\nfive',
    ],
    ['the same change', 'a\nb', 'a\nB', 'a\nB', 'a\nB'],
    [
      'one changed line',
      'a\nb\nc',
      'a\nmine\nc',
      'a\ntheirs\nc',
      'a\nmine\ntheirs\nc',
    ],
    ['a deletion against an edit', 'a\nb\nc', 'a\nc', 'a\nB\nc', 'a\nB\nc'],
    ['no change of mine', 'a', 'a', 'a\nb', 'a\nb'],
    ['an empty base', '', 'mine', 'theirs', 'mine\ntheirs'],
  ])('merges %s', (_name, base, mine, theirs, want) => {
    expect(mergeText(base, mine, theirs)).toBe(want)
  })

  it('keeps every line that either side wrote', () => {
    // Derive many small edits of one text from a fixed pseudo-random sequence.
    let seed = 7
    const random = (n: number) => {
      seed = (seed * 48271) % 2147483647
      return seed % n
    }
    const edit = (lines: string[], side: string) => {
      const next = [...lines]
      for (let i = 0; i < 3; i++) {
        next.splice(random(next.length + 1), random(3), `${side}${i}`)
      }
      return next
    }

    for (let round = 0; round < 500; round++) {
      // Merge two edits, and require each line that either added.
      const base = Array.from({ length: random(8) }, (_, i) => `base${i}`)
      const mine = edit(base, 'mine')
      const theirs = edit(base, 'theirs')
      const merged = mergeText(
        base.join('\n'),
        mine.join('\n'),
        theirs.join('\n'),
      ).split('\n')
      const added = [...mine, ...theirs].filter((l) => !l.startsWith('base'))
      expect(merged).toEqual(expect.arrayContaining(added))

      // A line that both sides kept stays, once.
      for (const line of base) {
        if (!mine.includes(line) || !theirs.includes(line)) continue
        expect(merged.filter((l) => l === line)).toEqual([line])
      }
    }
  })
})

describe('diffLines', () => {
  it('turns one text into the other', () => {
    const prev = ['a', 'b', 'c', 'd', 'e']
    const next = ['a', 'x', 'c', 'e', 'f']
    const rebuilt: string[] = []
    let at = 0
    for (const change of diffLines(prev, next)) {
      rebuilt.push(...prev.slice(at, change.start))
      rebuilt.push(...next.slice(change.nextStart, change.nextEnd))
      at = change.end
    }
    expect([...rebuilt, ...prev.slice(at)]).toEqual(next)
  })

  it('reports one change for two long texts with nothing in common', () => {
    const prev = Array.from({ length: 5000 }, (_, i) => `a${i}`)
    const next = Array.from({ length: 5000 }, (_, i) => `b${i}`)
    expect(diffLines(prev, next)).toEqual([
      { start: 0, end: 5000, nextStart: 0, nextEnd: 5000 },
    ])
  })
})

describe('moveIndex', () => {
  it.each([
    ['text added after the cursor', 'abc', 'abcdef', 2, 2],
    ['text added before the cursor', 'abc', 'xxabc', 2, 4],
    ['a cursor at the end of appended text', 'abc', 'abcdef', 3, 3],
    ['replaced text around the cursor', 'a123z', 'a9z', 3, 2],
  ])('follows %s', (_name, before, after, index, want) => {
    expect(moveIndex(before, after, index)).toBe(want)
  })
})
