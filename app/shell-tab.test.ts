import { describe, expect, it } from 'vitest'
import { buildObjectTypeMetadataMap } from '@s4wave/web/space/object-tree.js'

import {
  getTabNameFromPath,
  getTabObjectKey,
  isTabSpacePath,
} from './shell-tab.js'

const rehearsalQuestionId = '01mb9rzw5w6vxjd4ak44hbd496'
const rehearsalQuestionPath = `/u/1/so/space/-/glados/sessions/0rprb4rqy6dtq0534c918y6d1c/questions/${rehearsalQuestionId}`

describe('isTabSpacePath', () => {
  it('accepts a Space and none of its objects or other pages', () => {
    expect(isTabSpacePath('/u/1/so/space')).toBe(true)
    expect(isTabSpacePath('/u/1/so/space/-/files')).toBe(false)
    expect(isTabSpacePath('/u/1/settings')).toBe(false)
    expect(isTabSpacePath('/')).toBe(false)
  })
})

describe('getTabNameFromPath', () => {
  it('names the page that lists the Spaces', () => {
    expect(getTabNameFromPath('/u/1')).toBe('Spaces')
    expect(getTabNameFromPath('/u/1/join')).toBe('Session')
  })

  it('labels docs routes as Docs', () => {
    expect(getTabNameFromPath('/docs')).toBe('Docs')
    expect(getTabNameFromPath('/docs/developer/install')).toBe('Docs')
  })
  it('labels pairing routes with a descriptive tab name', () => {
    expect(getTabNameFromPath('/pair')).toBe('Pair device')
    expect(getTabNameFromPath('/pair/ABCD1234')).toBe('Pair device')
    expect(getTabNameFromPath('/u/1/pair')).toBe('Pair device')
  })

  it('labels link-device setup routes with a descriptive tab name', () => {
    expect(getTabNameFromPath('/setup/link-device')).toBe('Link device')
    expect(getTabNameFromPath('/u/1/setup/link-device')).toBe('Link device')
  })

  it('uses built-in object labels for space object routes', () => {
    expect(getTabNameFromPath('/u/1/so/space/-/unixfs')).toBe('Files')
    expect(getTabNameFromPath('/u/1/so/space/-/object-layout')).toBe('Layout')
  })

  it('humanizes generated object keys instead of showing the route', () => {
    expect(
      getTabNameFromPath('/u/1/so/space/-/gizmo/bootstrap/llm-session'),
    ).toBe('Llm Session')
  })

  it('avoids raw opaque IDs for unloaded Question and bare ID routes', () => {
    expect(getTabNameFromPath(rehearsalQuestionPath)).toBe('Question')
    expect(getTabNameFromPath(`/u/1/so/space/-/${rehearsalQuestionId}`)).toBe(
      'Object',
    )
  })

  it('uses loaded Question title signals and type metadata when provided', () => {
    // Prepare registered Question metadata for missing-title fallback coverage.
    const metadataById = buildObjectTypeMetadataMap([
      {
        typeId: 'glados/question',
        registrationId: 1,
        metadata: { displayName: 'Question' },
      },
    ])

    // Explicit, body, and provider titles take precedence over the path fallback.
    expect(
      getTabNameFromPath(rehearsalQuestionPath, {
        declaredTitle: '  Ship the release? \n Extra context',
      }),
    ).toBe('Ship the release?')
    expect(
      getTabNameFromPath(rehearsalQuestionPath, {
        body: { prompt: '\n Choose a build host \n Details' },
      }),
    ).toBe('Choose a build host')
    expect(
      getTabNameFromPath(rehearsalQuestionPath, {
        labelProvider: () => 'Provider Question Label',
      }),
    ).toBe('Provider Question Label')

    // Missing titles on bare opaque IDs resolve through type metadata.
    expect(
      getTabNameFromPath(`/u/1/so/space/-/${rehearsalQuestionId}`, {
        typeId: 'glados/question',
        metadataById,
      }),
    ).toBe('Question')
  })
})

describe('getTabObjectKey', () => {
  it('returns the object key of a Space object path', () => {
    expect(getTabObjectKey('/u/1/so/space/-/vm/build-box')).toBe('vm/build-box')
    expect(getTabObjectKey('/u/1/so/space/-/files/-/docs/readme.md')).toBe(
      'files',
    )
    expect(getTabObjectKey('/u/1/so/space')).toBe('')
    expect(getTabObjectKey('/docs')).toBe('')
  })
})
