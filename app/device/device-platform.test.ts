import { describe, expect, it } from 'vitest'

import { formatDevicePlatform } from './device-platform.js'

describe('formatDevicePlatform', () => {
  it('names known operating systems and keeps the architecture', () => {
    expect(formatDevicePlatform({ os: 'darwin', arch: 'arm64' })).toBe(
      'macOS · arm64',
    )
    expect(formatDevicePlatform({ os: 'linux', arch: 'amd64' })).toBe(
      'Linux · amd64',
    )
  })

  it('keeps an unknown id and drops missing parts', () => {
    expect(formatDevicePlatform({ os: 'plan9', arch: '' })).toBe('plan9')
    expect(formatDevicePlatform({ os: '', arch: 'riscv64' })).toBe('riscv64')
    expect(formatDevicePlatform(undefined)).toBe('')
  })
})
