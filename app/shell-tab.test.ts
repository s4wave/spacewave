import { describe, expect, it } from 'vitest'

import {
  getTabNameFromPath,
  getTabObjectKey,
  isTabSpacePath,
} from './shell-tab.js'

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
