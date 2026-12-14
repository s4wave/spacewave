import { describe, expect, it } from 'vitest'

import { gitErrorText, gitShortHash } from './git-copy.js'

describe('gitErrorText', () => {
  it('leads with what did not happen, then the error words', () => {
    expect(gitErrorText('repository', new Error('object not found'))).toBe(
      "Couldn't open this repository: object not found",
    )
    expect(gitErrorText('stage', 'index locked')).toBe(
      "Couldn't stage the file: index locked",
    )
  })

  it('ends the lead plainly when the error has no words', () => {
    expect(gitErrorText('history', new Error('  '))).toBe(
      "Couldn't load the history.",
    )
    expect(gitErrorText('files', undefined)).toBe("Couldn't load these files.")
  })
})

describe('gitShortHash', () => {
  it('keeps the first seven characters', () => {
    expect(gitShortHash('0123456789abcdef')).toBe('0123456')
    expect(gitShortHash(undefined)).toBe('')
  })
})
