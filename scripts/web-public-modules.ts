// web-public-modules lists the source files bldr serves as public
// @s4wave/web module paths. scripts/check-web-export-surface.ts guards their
// exports and knip.config.ts treats them as entrypoints.

import { existsSync, readFileSync, readdirSync } from 'node:fs'
import { join } from 'node:path'

const sourceExts = ['.ts', '.tsx', '.js', '.jsx', '.mjs', '.cjs']
const indexFiles = [
  'index.ts',
  'index.tsx',
  'index.js',
  'index.jsx',
  'index.mjs',
]

// readEntrypoints reads the @s4wave/web entrypoint list the spacewave-web
// manifest declares in bldr.star, the single source of the public surface.
export function readEntrypoints(root: string): string[] {
  const star = readFileSync(join(root, 'bldr.star'), 'utf8')
  const m = /web_pkg\("@s4wave\/web",\s*entrypoints=\[([^\]]*)\]/.exec(star)
  if (!m) {
    throw new Error('bldr.star declares no @s4wave/web entrypoints')
  }
  return [...m[1].matchAll(/"([^"]+)"/g)].map((e) => e[1])
}

// resolvePublicFiles mirrors bldr resolveSubpathEntrypoints: a subpath names
// a file, or a directory whose index and direct source files are served.
export function resolvePublicFiles(webRoot: string, subpaths: string[]) {
  const files = new Set<string>()
  for (const subpath of subpaths) {
    const rel = subpath.replace(/^\.\//, '')
    const direct = sourceExts.find((ext) =>
      existsSync(join(webRoot, rel + ext)),
    )
    if (direct) {
      files.add(rel + direct)
      continue
    }
    const dir = join(webRoot, rel)
    const idx = indexFiles.find((name) => existsSync(join(dir, name)))
    if (idx) files.add(join(rel, idx))
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      if (!entry.isFile() || entry.name.includes('.test.')) continue
      if (!sourceExts.some((ext) => entry.name.endsWith(ext))) continue
      if (entry.name.endsWith('.d.ts')) continue
      files.add(join(rel, entry.name))
    }
  }
  return [...files].sort()
}
