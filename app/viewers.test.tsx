import { describe, expect, it, vi } from 'vitest'

// Catalog queries must not import feature implementations before selection.
vi.mock('./unixfs/DriveViewer.js', () => {
  throw new Error('Drive implementation loaded while reading viewer metadata')
})
vi.mock('@s4wave/web/object/LayoutObjectViewer.js', () => {
  throw new Error('Layout implementation loaded while reading viewer metadata')
})

import {
  getAllObjectViewers,
  getObjectViewersForType,
  getProductObjectViewers,
} from './viewers.js'

function componentID(viewer: unknown): string {
  if (
    typeof viewer !== 'object' ||
    viewer == null ||
    !('componentID' in viewer) ||
    typeof viewer.componentID !== 'string'
  ) {
    throw new Error('viewer catalog entry has no component identifier')
  }
  return viewer.componentID
}

describe('viewer catalog split', () => {
  it('keeps base viewers out of the product catalog', () => {
    const productIDs = getProductObjectViewers().map(componentID)

    expect(productIDs).not.toContain('spacewave.object-layout.viewer')
    expect(productIDs).not.toContain('spacewave.debug.viewer')
    expect(productIDs).toContain('spacewave.unixfs.viewer')
  })

  it('names every viewer of the app as built in and no other', () => {
    const unlabelled = {
      componentID: 'downstream.notes.viewer',
      typeID: 'downstream/notes',
      name: 'Downstream Notes',
      component: () => null,
    }
    const viewers = getAllObjectViewers([unlabelled])
    expect(
      viewers
        .filter((viewer) => viewer.provenance?.tier !== 'builtin')
        .map(componentID),
    ).toEqual(['downstream.notes.viewer'])
  })

  it('merges base, product, and downstream viewers in app order', () => {
    const downstreamViewer = {
      componentID: 'downstream.notes.viewer',
      typeID: 'downstream/notes',
      name: 'Downstream Notes',
      component: () => null,
    }

    const viewerIDs = getAllObjectViewers([downstreamViewer]).map(componentID)

    expect(viewerIDs.slice(0, 2)).toEqual([
      'spacewave.object-layout.viewer',
      'spacewave.debug.viewer',
    ])
    expect(viewerIDs).toContain('spacewave.unixfs.viewer')
    expect(viewerIDs.at(-1)).toBe('downstream.notes.viewer')
  })

  // Precedence ranking breaks ties by componentID, which would put the
  // gallery ahead of the listing; the listing must stay the Drive default.
  it('opens UnixFS nodes in the listing viewer by default', () => {
    const ids = getObjectViewersForType('unixfs/fs-node').map(componentID)
    expect(ids.slice(0, 2)).toEqual([
      'spacewave.unixfs.viewer',
      'spacewave.unixfs.gallery',
    ])
  })

  it('finds downstream viewers by type', () => {
    const downstreamViewer = {
      componentID: 'downstream.notes.viewer',
      typeID: 'downstream/notes',
      name: 'Downstream Notes',
      component: () => null,
    }

    expect(
      getObjectViewersForType('downstream/notes', [downstreamViewer]),
    ).toContain(downstreamViewer)
  })
})
