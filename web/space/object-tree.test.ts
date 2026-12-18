import { describe, expect, it } from 'vitest'

import { keyName } from './object-tree.js'

describe('keyName', () => {
  it('skips trailing segments that repeat the type', () => {
    expect(keyName('sessions/01jd8/llm-session', 'glados/llm-session')).toBe(
      '01jd8',
    )
  })

  it('names a numbered object with its owner and role', () => {
    expect(keyName('forge/task/build/pass/1', 'forge/pass')).toBe(
      'build pass 1',
    )
    expect(keyName('pass/2', 'forge/pass')).toBe('pass 2')
    expect(keyName('runs/7', 'forge/pass')).toBe('runs 7')
  })

  it('keeps a lone number', () => {
    expect(keyName('3', 'forge/pass')).toBe('3')
  })
})
