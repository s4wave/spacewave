import { describe, expect, it, vi } from 'vitest'
import { V86ImageTypeID } from '@s4wave/sdk/vm/v86_typeid.pb.js'

import { V86Image } from '@s4wave/sdk/vm/v86.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

import { getV86CatalogErrorCopy, readV86Image } from './v86-images.js'

describe('readV86Image', () => {
  it('unmarshals typed V86Image metadata before decoding the entry', async () => {
    const typedData = V86Image.toBinary({
      name: 'Aperture Linux',
      platform: 'v86',
      tags: ['default'],
    })
    const unmarshal = vi.fn(
      (_req: { blockType?: string }, _signal: AbortSignal) =>
        Promise.resolve({
          found: true,
          data: typedData,
        }),
    )
    const cursor = {
      unmarshal,
      [Symbol.dispose]: vi.fn(),
    }
    const objectState = {
      accessWorldState: vi.fn().mockResolvedValue(cursor),
      [Symbol.dispose]: vi.fn(),
    }
    const world = {
      getObject: vi.fn().mockResolvedValue(objectState),
    } as unknown as IWorldState
    const signal = new AbortController().signal

    const entry = await readV86Image(world, 'v86image-default', signal)

    expect(unmarshal).toHaveBeenCalledWith(
      { blockType: V86ImageTypeID },
      signal,
    )
    expect(objectState[Symbol.dispose]).toHaveBeenCalledOnce()
    expect(entry?.objectKey).toBe('v86image-default')
    expect(entry?.image.name).toBe('Aperture Linux')
  })
})

describe('getV86CatalogErrorCopy', () => {
  it('translates an unpublished catalog error without exposing backend detail', () => {
    const raw =
      'build cdn world engine: cdn shared object has no published head'

    const copy = getV86CatalogErrorCopy(new Error(raw))

    expect(copy).toEqual({
      title: 'No VM images are published yet',
      detail: 'This image catalog has no published images yet.',
      unpublished: true,
    })
    expect(`${copy.title} ${copy.detail}`).not.toContain(raw)
  })

  it('gives other catalog failures a retryable user-level presentation', () => {
    const copy = getV86CatalogErrorCopy(new Error('dial tcp: connection reset'))

    expect(copy).toEqual({
      title: 'Image catalog unavailable',
      detail: 'The VM image catalog could not be loaded. Try again.',
      unpublished: false,
    })
  })
})
