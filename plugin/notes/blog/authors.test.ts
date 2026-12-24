import { describe, expect, it } from 'vitest'

import { parseAuthorRegistry } from './authors.js'

describe('parseAuthorRegistry', () => {
  it('keeps the text fields of an author', () => {
    expect(
      parseAuthorRegistry(
        'ada:\n  name: Ada\n  avatar: https://example.com/ada.png\n  url: https://example.com\n  bio: Writes\nbob:\n  avatar: ./bob.png\n',
      ),
    ).toEqual({
      ada: {
        name: 'Ada',
        avatar: 'https://example.com/ada.png',
        url: 'https://example.com',
        bio: 'Writes',
      },
      bob: {
        name: 'bob',
        avatar: './bob.png',
        url: undefined,
        bio: undefined,
      },
    })
  })

  it('drops an avatar that is not a safe URL', () => {
    for (const avatar of [
      'file:///etc/passwd',
      'smb://host/share/a.png',
      'data:image/svg+xml;base64,PHN2Zy8+',
      '//evil.example/a.png',
      '42',
      '[https://example.com/a.png]',
      '{src: https://example.com/a.png}',
    ]) {
      const registry = parseAuthorRegistry(
        `ada:\n  name: Ada\n  avatar: ${avatar}\n`,
      )
      expect(registry.ada.avatar).toBeUndefined()
    }
  })

  it('drops a field that is not text', () => {
    expect(
      parseAuthorRegistry('ada:\n  name: {a: 1}\n  url: [x]\n  bio: {b: 2}\n')
        .ada,
    ).toEqual({
      name: 'ada',
      avatar: undefined,
      url: undefined,
      bio: undefined,
    })
  })
})
