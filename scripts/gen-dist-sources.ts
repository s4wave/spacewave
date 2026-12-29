// gen-dist-sources writes the go:embed lists of dist.go and web/dist.go: the
// TypeScript and CSS sources a downstream app needs to typecheck and bundle
// its Spacewave imports. The list holds every public @s4wave/web module
// bldr.star declares, the extra roots below, and all they import.
//
// bldr/dist.go also embeds Go, HTML and build files, so its list stays
// written by hand. The script fails when a source imports a bldr/ file which
// that list lacks.
//
// Run it from the repository root:
//   bun scripts/gen-dist-sources.ts          write both lists
//   bun scripts/gen-dist-sources.ts --check  fail when a list is out of date

import {
  existsSync,
  readFileSync,
  readdirSync,
  statSync,
  writeFileSync,
} from 'node:fs'
import { posix } from 'node:path'

import { readEntrypoints, resolvePublicFiles } from './web-public-modules.js'

// extraRoots are the sources that downstream apps import and no public
// @s4wave/web module does.
const extraRoots = [
  'app/canvas/GraphLinkPill.tsx',
  'app/quickstart/perf-test.ts',
  'app/space/space-settings.ts',
  'app/urls.ts',
  'app/wizard/intro.ts',
  'db/volume/volume.pb.ts',
  'resource/resource.pb.ts',
  'resource/resource_srpc.pb.ts',
  'resource/state/state.pb.ts',
  'resource/state/state_srpc.pb.ts',
  'resource/view.pb.ts',
  'sdk/app/plugin.ts',
  'sdk/device/device.ts',
  'sdk/flowgraph/index.ts',
  'sdk/forge/execution.ts',
  'sdk/prom/prom.ts',
  'sdk/scene/scene_typeid.pb.ts',
  'sdk/sync/index.ts',
  'sdk/vm/vmv86.ts',
  'sdk/world/wizard/wizard-ending.ts',
  'web/object/inspector/index.ts',
  'web/react-css.d.ts',
  'web/ui/path/index.ts',
]

// excludedRoots are public modules a downstream app cannot build. KitDebug
// imports the separate @s4wave/ui package, which no dist.go embeds.
const excludedRoots = new Set(['web/debug/KitDebug.tsx'])

const importPattern =
  /(?:\bfrom\s*|\bimport\s*(?:\(\s*)?|@import\s*)["']([^"']+)["']/gm

// isFile reports whether path names a regular file.
function isFile(path: string): boolean {
  return existsSync(path) && statSync(path).isFile()
}

// importTarget resolves an import of source to a repository path, or null
// for a package outside this repository.
function importTarget(source: string, spec: string): string | null {
  if (spec.startsWith('@s4wave/')) {
    return spec.slice('@s4wave/'.length)
  }
  if (spec.startsWith('.')) {
    return posix.normalize(posix.join(posix.dirname(source), spec))
  }
  return null
}

// candidates lists the files an import of target may resolve to.
function candidates(target: string): string[] {
  const ext = posix.extname(target)
  if (ext === '.js') {
    const base = target.slice(0, -3)
    return [base + '.ts', base + '.tsx']
  }
  if (ext === '') {
    return [
      target + '.ts',
      target + '.tsx',
      posix.join(target, 'index.ts'),
      posix.join(target, 'index.tsx'),
    ]
  }
  return [target]
}

// importClosure returns roots and every repository file they import. It does
// not follow imports out of bldr/, whose list is written by hand.
function importClosure(roots: string[], failures: string[]): string[] {
  const seen = new Set(roots)
  for (const source of seen) {
    if (source.startsWith('bldr/') || !/\.(ts|tsx|css)$/.test(source)) {
      continue
    }
    for (const match of readFileSync(source, 'utf8').matchAll(importPattern)) {
      const target = importTarget(source, match[1])
      if (target === null) {
        continue
      }
      const file = candidates(target).find(isFile)
      if (file) {
        seen.add(file)
      } else {
        failures.push(`${source} imports ${match[1]}, which names no file`)
      }
    }
  }
  return [...seen].sort()
}

// bldrEmbeds expands the go:embed patterns of bldr/dist.go into repository
// paths. A pattern names a file or a glob of files, never a directory.
function bldrEmbeds(): Set<string> {
  const files = new Set<string>()
  const source = readFileSync('bldr/dist.go', 'utf8')
  for (const line of source.matchAll(/^\/\/go:embed (.+)$/gm)) {
    for (const pattern of line[1].trim().split(/\s+/)) {
      for (const file of new Bun.Glob(pattern).scanSync({ cwd: 'bldr' })) {
        files.add(posix.join('bldr', file))
      }
    }
  }
  return files
}

// withEmbeds replaces the go:embed list in the text of a dist.go.
function withEmbeds(source: string, files: string[]): string {
  const lines = source.split('\n').filter((l) => !l.startsWith('//go:embed '))
  const at = lines.indexOf('var DistSources embed.FS')
  if (at === -1) {
    throw new Error('dist.go declares no DistSources')
  }
  lines.splice(at, 0, ...files.map((file) => '//go:embed ' + file))
  return lines.join('\n')
}

// publicRoots lists the public @s4wave/web modules and stylesheets, without
// the .view.ts files that describe a component to the design tools.
function publicRoots(): string[] {
  const entrypoints = readEntrypoints('.')
  const roots = resolvePublicFiles('web', entrypoints).filter(
    (file) => !file.endsWith('.view.ts'),
  )
  for (const entrypoint of entrypoints) {
    const dir = posix.join('web', entrypoint)
    if (!existsSync(dir) || !statSync(dir).isDirectory()) {
      continue
    }
    for (const name of readdirSync(dir)) {
      if (name.endsWith('.css')) {
        roots.push(posix.join(entrypoint, name))
      }
    }
  }
  return roots
    .map((file) => posix.join('web', file))
    .filter((file) => !excludedRoots.has(file))
}

const failures: string[] = []
const files = importClosure([...publicRoots(), ...extraRoots], failures)
const bldr = bldrEmbeds()
for (const file of files) {
  if (file.startsWith('bldr/') && !bldr.has(file)) {
    failures.push(
      `${file} is imported but not embedded; add it to bldr/dist.go`,
    )
  }
}

const check = process.argv.includes('--check')
const inWeb = (file: string) => file.startsWith('web/')
const outputs: [string, string[]][] = [
  ['dist.go', files.filter((f) => !inWeb(f) && !f.startsWith('bldr/'))],
  ['web/dist.go', files.filter(inWeb).map((f) => f.slice('web/'.length))],
]
for (const [path, list] of outputs) {
  const current = readFileSync(path, 'utf8')
  const next = withEmbeds(current, list)
  if (next === current) {
    continue
  }
  if (check) {
    failures.push(`${path} is out of date; run bun run gen:dist-sources`)
  } else if (failures.length === 0) {
    writeFileSync(path, next)
  }
}
if (failures.length > 0) {
  console.error(failures.join('\n'))
  process.exit(1)
}
