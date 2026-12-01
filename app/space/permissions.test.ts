import { describe, expect, it } from 'vitest'

import { SOParticipantRole } from '@s4wave/core/sobject/sobject.pb.js'

import { canDeleteSpaceObject, canRenameSpace } from './permissions.js'

describe('canRenameSpace', () => {
  it.each(['local', 'spacewave'])(
    'allows rename with manage permission (%s)',
    (provider) => {
      expect(canRenameSpace(provider, true)).toBe(true)
    },
  )

  it.each(['local', 'spacewave'])(
    'blocks rename without manage permission (%s)',
    (provider) => {
      expect(canRenameSpace(provider, false)).toBe(false)
    },
  )

  it('blocks rename for unsupported providers', () => {
    expect(canRenameSpace('other', true)).toBe(false)
  })
})

describe('canDeleteSpaceObject', () => {
  it.each([
    ['local', SOParticipantRole.SOParticipantRole_WRITER],
    ['local', SOParticipantRole.SOParticipantRole_OWNER],
    ['spacewave', SOParticipantRole.SOParticipantRole_WRITER],
    ['spacewave', SOParticipantRole.SOParticipantRole_OWNER],
  ])('allows %s roles that can apply object mutations', (provider, role) => {
    expect(canDeleteSpaceObject(provider, role)).toBe(true)
  })

  it.each([
    ['local', undefined],
    ['local', SOParticipantRole.SOParticipantRole_READER],
    ['spacewave', undefined],
    ['spacewave', SOParticipantRole.SOParticipantRole_UNKNOWN],
    ['spacewave', SOParticipantRole.SOParticipantRole_READER],
  ])('blocks %s roles that cannot apply object mutations', (provider, role) => {
    expect(canDeleteSpaceObject(provider, role)).toBe(false)
  })

  it('blocks unsupported providers', () => {
    expect(
      canDeleteSpaceObject('other', SOParticipantRole.SOParticipantRole_OWNER),
    ).toBe(false)
  })
})
