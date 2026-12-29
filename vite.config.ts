import { defineConfig } from 'vite'
import { resolve } from 'path'
import { existsSync } from 'node:fs'
import { dirname } from 'node:path'
import { fileURLToPath } from 'node:url'

import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

import {
  buildGoAliases,
  goTsResolver,
} from './bldr/web/bundler/vite/go-ts-resolver.js'
import { layerCssModules } from './bldr/web/bundler/vite/css-module-layer.js'

const __dirname = dirname(fileURLToPath(import.meta.url))

const bldrDistRoot =
  process.env['BLDR_DIST_ROOT'] || resolve(__dirname, '.bldr/src')

// resolveBldrSourcePath resolves a bldr path to its generated export under
// bldrDistRoot when one exists, and otherwise to the checked-in bldr source.
// A fresh checkout or linked worktree has no generated tree, so every alias,
// patterned or not, must fall back to the source.
function resolveBldrSourcePath(...segments: string[]) {
  const isPatternReplacement = segments.some((segment) => segment.includes('$'))
  const patternProbeSegments = segments
    .map((segment) => segment.split('$')[0])
    .filter((segment) => segment.length > 0)
  const monorepoPath = resolve(bldrDistRoot, 'bldr', ...segments)
  const monorepoProbePath = resolve(
    bldrDistRoot,
    'bldr',
    ...patternProbeSegments,
  )
  if (
    existsSync(monorepoPath) ||
    (isPatternReplacement && existsSync(monorepoProbePath))
  ) {
    return monorepoPath
  }
  const distPath = resolve(bldrDistRoot, ...segments)
  const distProbePath = resolve(bldrDistRoot, ...patternProbeSegments)
  if (
    existsSync(distPath) ||
    (isPatternReplacement && existsSync(distProbePath))
  ) {
    return distPath
  }
  return resolve(__dirname, 'bldr', ...segments)
}

export default defineConfig({
  build: {
    assetsInlineLimit: 2048,
    rolldownOptions: {
      // The input is overridden by bldr, but useful for "vite build" testing.
      input: {
        app: resolve(__dirname, './app/App.tsx'),
        renderBoundApp: resolve(__dirname, './app/render-bound-app.tsx'),
      },
      preserveEntrySignatures: 'strict',
      output: {
        format: 'es',
        codeSplitting: {
          groups: [{ name: 'initial-deps', tags: ['$initial'] }],
        },
      },
    },
  },

  resolve: {
    alias: [
      ...buildGoAliases(__dirname),
      {
        find: '@aptre/bldr',
        replacement: resolveBldrSourcePath('web/bldr/index.js'),
      },
      {
        find: '@aptre/bldr-react',
        replacement: resolveBldrSourcePath('web/bldr-react/index.js'),
      },
      {
        find: /^@aptre\/bldr-sdk$/,
        replacement: resolveBldrSourcePath('sdk/plugin.ts'),
      },
      {
        find: /^@aptre\/bldr-sdk\/(.*)$/,
        replacement: resolveBldrSourcePath('sdk/$1'),
      },
      {
        find: /^@s4wave\/app\/(.*)$/,
        replacement: resolve(__dirname, './app/$1'),
      },
      {
        find: '@s4wave/app',
        replacement: resolve(__dirname, './app'),
      },
      {
        find: /^@s4wave\/code\/(.*)$/,
        replacement: resolve(__dirname, './plugin/code/$1'),
      },
      {
        find: /^@s4wave\/web\/(.*)$/,
        replacement: resolve(__dirname, './web/$1'),
      },
      {
        find: '@s4wave/web',
        replacement: resolve(__dirname, './web'),
      },
      {
        find: '@s4wave/ui',
        replacement: resolve(__dirname, './packages/ui/src/index.ts'),
      },
      {
        find: 'spacewave/app',
        replacement: resolve(__dirname, './sdk/app/index.ts'),
      },
      {
        find: 'spacewave/view',
        replacement: resolve(__dirname, './web/app-view/index.ts'),
      },
      {
        find: /^@s4wave\/core\/(.*)$/,
        replacement: resolve(__dirname, './core/$1'),
      },
      {
        find: /^@s4wave\/media\/(.*)$/,
        replacement: resolve(__dirname, './media/$1'),
      },
      {
        find: /^@s4wave\/resource\/(.*)$/,
        replacement: resolve(__dirname, './resource/$1'),
      },
      {
        find: /^@s4wave\/sdk\/(.*)$/,
        replacement: resolve(__dirname, './sdk/$1'),
      },
      {
        find: '@s4wave/sdk',
        replacement: resolve(__dirname, './sdk'),
      },
    ],
  },

  plugins: [layerCssModules(), react(), tailwindcss(), goTsResolver(__dirname)],
})
