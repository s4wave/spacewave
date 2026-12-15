import { GoogleCloudAuthPlugin } from '3d-tiles-renderer/core/plugins'

import googleMapsLogo from './google-maps-logo.svg'
import type { GlobeSession } from './scene-viewer-state.js'

// GLOBE_ROOT is the provider's root tileset URL, the base every tile URI in
// the session's root resolves against. Nothing fetches it: the cloud made
// that request when it opened the session.
export const GLOBE_ROOT = 'https://tile.googleapis.com/v1/3dtiles/root.json'

// GLOBE_HOST and GLOBE_DATASETS bound the provider URLs a session reads: the
// tiles under the datasets path, the only path the cloud's tile route serves.
const GLOBE_HOST = 'tile.googleapis.com'
const GLOBE_DATASETS = '/v1/3dtiles/datasets/'

// globeTileURL is where a session reads the provider tile at url: the cloud's
// tile route plus the tile's path, with the tile's provider session, or the
// root's, and the session's ticket. It is null for a URL outside the tiles,
// such as the billed root, which the session never reads.
export function globeTileURL(
  url: string,
  session: GlobeSession,
  token: string,
): string | null {
  let tile: URL
  try {
    tile = new URL(url)
  } catch {
    return null
  }
  if (
    tile.protocol !== 'https:' ||
    tile.host !== GLOBE_HOST ||
    !tile.pathname.startsWith(GLOBE_DATASETS)
  ) {
    return null
  }
  const target = new URL(session.tilesUrl.replace(/\/+$/, '') + tile.pathname)
  target.searchParams.set('session', tile.searchParams.get('session') ?? token)
  target.searchParams.set('ticket', session.ticket)
  return target.toString()
}

// Tileset is the part of a tileset the session token is read from.
interface Tileset {
  root?: TileNode
}

interface TileNode {
  content?: { uri?: string }
  children?: TileNode[]
}

// rootToken is the provider session named by the first content URI in the
// root tileset, which the provider adds to every tile it links from there.
export function rootToken(tileset: Tileset): string {
  const stack = tileset.root ? [tileset.root] : []
  for (let tile = stack.pop(); tile; tile = stack.pop()) {
    const uri = tile.content?.uri
    if (uri) {
      return new URL(uri, GLOBE_ROOT).searchParams.get('session') ?? ''
    }
    stack.push(...(tile.children ?? []).toReversed())
  }
  return ''
}

// GlobeTilesPlugin draws the provider's ground through one open globe
// session. It keeps GoogleCloudAuthPlugin's renderer settings and attribution
// collection, answers the root from the session instead of the network, and
// reads each tile through the cloud's tile route with the ticket, never with
// a provider key. After the session's expiresAt it reads nothing more, since
// the cloud would refuse the ticket. Its attributions carry Google's "Google
// Maps" logo, as the Map Tiles policies require.
export class GlobeTilesPlugin extends GoogleCloudAuthPlugin {
  private readonly session: GlobeSession
  private readonly root: Tileset
  private readonly token: string
  private readonly now: () => number

  constructor(session: GlobeSession, now: () => number = Date.now) {
    super({ apiToken: '', logoUrl: googleMapsLogo })
    this.session = session
    this.root = JSON.parse(new TextDecoder().decode(session.root)) as Tileset
    this.token = rootToken(this.root)
    this.now = now
  }

  // fetchData answers the root with a copy of the session's root, since the
  // renderer annotates what it loads, and a tile with the cloud's answer.
  async fetchData(url: string, options?: RequestInit): Promise<unknown> {
    if (this.now() >= this.session.expiresAt) {
      throw new Error('The globe session ended')
    }
    if (url === GLOBE_ROOT) return structuredClone(this.root)
    const target = globeTileURL(url, this.session, this.token)
    if (!target) throw new Error(`The globe session reads no ${url}`)
    // The ticket is the only credential; the browser's cache follows the
    // provider's Cache-Control, which the cloud forwards.
    return fetch(target, { ...options, credentials: 'omit' })
  }
}
