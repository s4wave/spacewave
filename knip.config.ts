// knip.config.ts configures the dead-code ratchet (scripts/check-knip-ratchet.ts).
//
// Every public @s4wave/web module path is an entrypoint: bldr serves it to
// plugins and Space apps, so its exports are used even when nothing in this
// repository imports them. The list comes from bldr.star through
// scripts/web-public-modules.ts, the same resolver the export-surface check
// uses.

import type { KnipConfig } from 'knip'

import {
  readEntrypoints,
  resolvePublicFiles,
} from './scripts/web-public-modules.js'

const webPublicEntries = resolvePublicFiles(
  `${import.meta.dirname}/web`,
  readEntrypoints(import.meta.dirname),
).map((file) => `web/${file}`)

const config: KnipConfig = {
  entry: [
    'app/App.tsx',
    'app/prerender/startup.tsx',
    'app/prerender/entry-server.tsx',
    'web/entry.ts',
    'plugin/code/entry.ts',
    'plugin/notes/{backend.ts,NotebookViewer.tsx,BlogViewer.tsx,DocsViewer.tsx,NotesWizardViewer.tsx}',
    'plugin/colors/{app.ts,view.tsx}',
    'plugin/v86/{backend.ts,VmV86Viewer.tsx}',
    'plugin/scene/{backend.ts,SceneViewer.tsx}',
    'plugin/timeline/{backend.ts,TimelineViewer.tsx}',
    'sdk/index.ts',
    // Published outside this repository: the carried Space app SDK
    // (scripts/gen-carried-sdk.ts), spacewave/view, and @s4wave/ui.
    'sdk/app/{index,plugin}.ts',
    'web/app-view/index.ts',
    'packages/ui/src/index.ts',
    '**/*.view.ts',
    'web/{object/inspector,ui/path}/index.ts',
    ...webPublicEntries,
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
