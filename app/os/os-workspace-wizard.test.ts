import { describe, expect, it } from 'vitest'

import { osWorkspaceTargetKey } from './os-workspace-wizard.js'

describe('osWorkspaceTargetKey', () => {
  it('keeps one OS Config key per wizard', () => {
    expect(osWorkspaceTargetKey('wizard/os-config-3')).toBe(
      'os/workspace/os-config-3',
    )
    expect(osWorkspaceTargetKey('wizard/os-config-3')).toBe(
      osWorkspaceTargetKey('wizard/os-config-3'),
    )
  })

  it('names a key for a wizard key that ends in a slash', () => {
    expect(osWorkspaceTargetKey('wizard/')).toBe('os/workspace/config')
  })
})
