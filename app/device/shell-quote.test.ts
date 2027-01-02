import { execFileSync } from 'node:child_process'
import { describe, expect, it } from 'vitest'

import { quoteShellArg } from './shell-quote.js'

describe('quoteShellArg', () => {
  it('leaves safe shell tokens unquoted and safely quotes metacharacters', () => {
    expect(quoteShellArg('Device')).toBe('Device')
    expect(quoteShellArg('Prod SSH')).toBe("'Prod SSH'")
  })

  it('round-trips backslashes, quotes, and command substitutions through /bin/sh unchanged', () => {
    const adversarial = [
      'Host \\"$(id)\\" \\\\',
      "it's `uname` $HOME !hist",
      'trailing\\',
      'line1\nline2',
      '',
    ]
    for (const value of adversarial) {
      const quoted = quoteShellArg(value)
      const out = execFileSync('/bin/sh', ['-c', `printf '%s' ${quoted}`], {
        encoding: 'utf8',
      })
      expect(out).toBe(value)
    }
  })
})
