import { describe, expect, it } from 'vitest'

import { splatChoices, splatURL, UnixFSSplatPlugin } from './splat-source.js'

// files is a UnixFS object holding a tileset and a single splat file.
const files: Record<string, string> = {
  'scene/tileset.json': JSON.stringify({
    root: { content: { uri: 'tiles/0/0.glb' } },
  }),
  'scene/tiles/0/0.glb': 'root tile',
  'clips/my room #2.glb': 'one splat',
}

// source is a plugin over files, recording each path it reads.
function source() {
  const reads: string[] = []
  const plugin = new UnixFSSplatPlugin({
    read: (path) => {
      reads.push(path)
      const data = files[path]
      if (data === undefined) throw new Error(`no file ${path}`)
      return Promise.resolve(new TextEncoder().encode(data).buffer)
    },
  })
  return { plugin, reads }
}

const text = (data: unknown) => new TextDecoder().decode(data as ArrayBuffer)

describe('UnixFSSplatPlugin', () => {
  it('streams a tileset and resolves its tiles beside it', async () => {
    const { plugin, reads } = source()
    const url = splatURL('/scene/tileset.json')
    const tileset = (await plugin.fetchData(url)) as {
      root: { content: { uri: string } }
    }
    // The renderer resolves a tile's URI against its tileset's URL.
    const tile = new URL(tileset.root.content.uri, url).toString()
    expect(text(await plugin.fetchData(tile))).toBe('root tile')
    expect(reads).toEqual(['scene/tileset.json', 'scene/tiles/0/0.glb'])
  })

  it('wraps a single splat file in a one-tile tileset', async () => {
    const { plugin, reads } = source()
    const url = splatURL('clips/my room #2.glb')
    const tileset = (await plugin.fetchData(url)) as {
      root: { content: { uri: string } }
    }
    expect(reads).toEqual([])
    const tile = new URL(tileset.root.content.uri, url).toString()
    expect(text(await plugin.fetchData(tile))).toBe('one splat')
    expect(reads).toEqual(['clips/my room #2.glb'])
  })

  it('answers nothing outside the splat origin', () => {
    expect(source().plugin.fetchData('https://example.com/a.glb')).toBeNull()
  })
})

describe('splatChoices', () => {
  it("lists tilesets and the GLBs outside them, not a tileset's tiles", () => {
    expect(
      splatChoices([
        '/scene/tiles/1/0.glb',
        '/scene/tileset.json',
        '/room.glb',
        '/scene/tiles/0/0.glb',
        '/other/a.glb',
      ]),
    ).toEqual(['/other/a.glb', '/room.glb', '/scene/tileset.json'])
  })
})
