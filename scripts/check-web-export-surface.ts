// check-web-export-surface fails when a runtime export disappears from a
// public @s4wave/web module path.
//
// bldr serves every direct, non-test source file of each @s4wave/web
// entrypoint directory declared in bldr.star as its own module
// (bldr-web-pkg/@s4wave/web/<dir>/<file>.mjs, see
// bldr/web/pkg/entrypoints.go resolveSubpathEntrypoints). Plugins and Space
// apps built against an earlier release import those paths at runtime, so a
// name removed from one of them breaks every such build with "does not
// provide an export named". Moving code is fine as long as the old path keeps
// re-exporting the name.
//
// The script bundles every public module with rolldown, keeping bare package
// imports external, and records each entry's runtime export names. Type-only
// exports erase at build time and are not part of the runtime surface.
// web/export-surface.json holds the committed surface. The check fails on any
// path or name in the snapshot that the tree no longer provides; additions
// pass and are recorded with --write.
//
// Run it from the repository root:
//   bun scripts/check-web-export-surface.ts          check against the snapshot
//   bun scripts/check-web-export-surface.ts --write  refresh the snapshot

import { existsSync, readFileSync, writeFileSync } from 'node:fs'
import { join, relative, resolve } from 'node:path'
import { rolldown } from 'rolldown'

import { readEntrypoints, resolvePublicFiles } from './web-public-modules.js'

// Surface maps a public module path (relative to web/, without extension) to
// its sorted runtime export names.
export type Surface = Record<string, string[]>

const snapshotRel = 'web/export-surface.json'
// computeSurface bundles the public modules and returns their export names.
export async function computeSurface(rootPath: string): Promise<Surface> {
  const root = resolve(rootPath)
  const webRoot = join(root, 'web')
  const files = resolvePublicFiles(webRoot, readEntrypoints(root))
  const input: Record<string, string> = {}
  for (const file of files) {
    input[file.replace(/\.[^./]+$/, '')] = join(webRoot, file)
  }
  const bundle = await rolldown({
    input,
    cwd: root,
    logLevel: 'silent',
    // Bare package imports and asset imports stay external: only relative
    // source modules contribute names through re-exports.
    external: (id, importer) => {
      if (!importer) return false
      if (/\.(css|svg|png|jpe?g|webp|gif|woff2?|wasm)(\?.*)?$/.test(id)) {
        return true
      }
      if (id.includes('?')) return true
      return !id.startsWith('.') && !id.startsWith('/')
    },
    preserveEntrySignatures: 'strict',
  })
  try {
    const { output } = await bundle.generate({ format: 'esm' })
    const surface: Surface = {}
    for (const chunk of output) {
      if (chunk.type !== 'chunk' || !chunk.isEntry) continue
      surface[chunk.name] = [...chunk.exports].sort()
    }
    return Object.fromEntries(
      Object.entries(surface).sort(([a], [b]) => a.localeCompare(b)),
    )
  } finally {
    await bundle.close()
  }
}

// missingExports lists snapshot names the current surface no longer provides.
export function missingExports(snapshot: Surface, current: Surface): string[] {
  const missing: string[] = []
  for (const [path, names] of Object.entries(snapshot)) {
    const have = new Set(current[path] ?? [])
    if (!(path in current)) {
      missing.push(`web/${path}: module removed`)
      continue
    }
    for (const name of names) {
      if (!have.has(name)) missing.push(`web/${path}: ${name}`)
    }
  }
  return missing
}

async function main() {
  const root = resolve(
    process.argv.find((a) => a.startsWith('--root='))?.slice(7) ?? '.',
  )
  const write = process.argv.includes('--write')
  const current = await computeSurface(root)
  const snapshotPath = join(root, snapshotRel)
  if (write) {
    // Keep names the snapshot already promises so --write never drops a
    // public export; removing one requires editing the snapshot by hand.
    const prior: Surface = existsSync(snapshotPath)
      ? (JSON.parse(readFileSync(snapshotPath, 'utf8')) as Surface)
      : {}
    const missing = missingExports(prior, current)
    if (missing.length) {
      console.error(
        `refusing to write: ${missing.length} public exports missing`,
      )
      for (const line of missing) console.error(`  ${line}`)
      process.exit(1)
    }
    writeFileSync(snapshotPath, JSON.stringify(current, null, 2) + '\n')
    console.log(`wrote ${relative(process.cwd(), snapshotPath)}`)
    return
  }
  const snapshot = JSON.parse(readFileSync(snapshotPath, 'utf8')) as Surface
  const missing = missingExports(snapshot, current)
  if (missing.length) {
    console.error(
      `${missing.length} public @s4wave/web exports disappeared. Plugins built against an earlier release import them at runtime; re-export each name from its old module path:`,
    )
    for (const line of missing) console.error(`  ${line}`)
    process.exit(1)
  }
  const modules = Object.keys(current).length
  const added = Object.keys(current).filter((p) => !(p in snapshot)).length
  console.log(
    `web export surface ok: ${modules} modules${added ? `, ${added} new (run with --write to record)` : ''}`,
  )
}

if (import.meta.main) {
  await main()
}
