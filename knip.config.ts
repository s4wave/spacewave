// knip.config.ts configures the dead-code ratchet (scripts/check-knip-ratchet.ts).
//
// Every public @s4wave/web and @s4wave/code module path is an entrypoint: bldr
// serves it to plugins and Space apps, so its exports are used even when
// nothing in this repository imports them. The list comes from bldr.star through
// scripts/web-public-modules.ts, the same resolver the export-surface check
// uses.

import { readFileSync, readdirSync } from 'node:fs'
import { dirname, join } from 'node:path'

import type { KnipConfig } from 'knip'

import {
  readEntrypoints,
  resolvePublicFiles,
} from './scripts/web-public-modules.js'

const webPublicEntries = resolvePublicFiles(
  `${import.meta.dirname}/web`,
  readEntrypoints(import.meta.dirname),
).map((file) => `web/${file}`)

const codePublicEntries = resolvePublicFiles(
  `${import.meta.dirname}/plugin/code`,
  readEntrypoints(import.meta.dirname, '@s4wave/code'),
).map((file) => `plugin/code/${file}`)

// goBundleEntries lists the files Go plugins bundle through //bldr:esbuild
// and //bldr:vite directives. bldr loads them by path from the Go package, so
// no TypeScript import reaches them. Each non-flag directive argument names a
// file relative to the directive's Go package directory.
function goBundleEntries(root: string, dirs: string[]): string[] {
  const entries: string[] = []
  for (const dir of dirs) {
    const files = readdirSync(join(root, dir), { recursive: true })
    for (const file of files) {
      const rel = join(dir, String(file))
      if (!rel.endsWith('.go') || rel.includes('/testdata/')) continue
      const src = readFileSync(join(root, rel), 'utf8')
      for (const m of src.matchAll(/^\/\/bldr:(?:esbuild|vite) (.+)$/gm)) {
        for (const arg of m[1].trim().split(/\s+/)) {
          if (!arg.startsWith('-')) entries.push(join(dirname(rel), arg))
        }
      }
    }
  }
  return entries.sort()
}

const config: KnipConfig = {
  entry: [
    'app/App.tsx',
    'app/prerender/startup.tsx',
    'app/prerender/entry-server.tsx',
    // vite.ssr.config.ts builds the post-bldr prerender step from it.
    'app/prerender/build.ts',
    'web/entry.ts',
    'plugin/code/entry.ts',
    'plugin/notes/{backend.ts,NotebookViewer.tsx,BlogViewer.tsx,DocsViewer.tsx,NotesWizardViewer.tsx}',
    'plugin/colors/{app.ts,view.tsx}',
    'plugin/v86/{backend.ts,VmV86Viewer.tsx}',
    'plugin/scene/{backend.ts,SceneViewer.tsx}',
    'plugin/timeline/{backend.ts,TimelineViewer.tsx}',
    ...goBundleEntries(import.meta.dirname, [
      'app',
      'web',
      'core',
      'sdk',
      'plugin',
    ]),
    'sdk/index.ts',
    // Published outside this repository: the carried Space app SDK
    // (scripts/gen-carried-sdk.ts), spacewave/view, and @s4wave/ui.
    'sdk/app/{index,plugin}.ts',
    'web/app-view/index.ts',
    'packages/ui/src/index.ts',
    '**/*.view.ts',
    'web/{object/inspector,ui/path}/index.ts',
    ...webPublicEntries,
    ...codePublicEntries,
    'scripts/*.{ts,js}',
    'cmd/*.ts',
    '.githooks/*.ts',
    'lint/oxlint/*.mjs',
    'oxlint.config.ts',
  ],
  project: [
    'app/**/*.{ts,tsx}',
    'web/**/*.{ts,tsx}',
    'core/**/*.{ts,tsx}',
    'media/**/*.{ts,tsx}',
    'resource/**/*.{ts,tsx}',
    'sdk/**/*.{ts,tsx}',
    'plugin/**/*.{ts,tsx}',
    'scripts/**/*.{ts,tsx}',
  ],
  ignore: [
    '**/*.pb.ts',
    '**/*.pb.js',
    '**/*_pb.ts',
    '**/*.esm.js',
    '**/*.d.ts',
    '**/testdata/**',
    'vendor/**',
    'bldr/**',
    'dist/**',
    '.bldr/**',
    '.bldr-dist/**',
    'prototypes/**',
    'e2e/**',
  ],
  ignoreDependencies: ['.*'],
  ignoreBinaries: ['.*'],
}

export default config
