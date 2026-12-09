import path from 'node:path'

import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

const repoRoot = path.resolve(import.meta.dirname, '../..')

export default defineConfig({
  root: import.meta.dirname,
  plugins: [tailwindcss(), react()],
  resolve: {
    alias: [
      {
        find: /^@s4wave\/web\/(.*)\.js$/,
        replacement: path.join(repoRoot, 'web/$1'),
      },
      {
        find: /^@s4wave\/web\/(.*)$/,
        replacement: path.join(repoRoot, 'web/$1'),
      },
      {
        find: /^@s4wave\/sdk\/(.*)\.js$/,
        replacement: path.join(repoRoot, 'sdk/$1'),
      },
      {
        find: /^@s4wave\/sdk\/(.*)$/,
        replacement: path.join(repoRoot, 'sdk/$1'),
      },
      {
        find: /^@s4wave\/core\/(.*)\.js$/,
        replacement: path.join(repoRoot, 'core/$1'),
      },
      {
        find: /^@s4wave\/core\/(.*)$/,
        replacement: path.join(repoRoot, 'core/$1'),
      },
      {
        find: /^@s4wave\/net\/(.*)\.js$/,
        replacement: path.join(repoRoot, 'net/$1'),
      },
      {
        find: /^@s4wave\/net\/(.*)$/,
        replacement: path.join(repoRoot, 'net/$1'),
      },
      {
        find: /^@s4wave\/app\/(.*)\.js$/,
        replacement: path.join(repoRoot, 'app/$1'),
      },
      {
        find: /^@s4wave\/app\/(.*)$/,
        replacement: path.join(repoRoot, 'app/$1'),
      },
      {
        find: /^@aptre\/bldr-sdk\/(.*)\.js$/,
        replacement: path.join(repoRoot, 'bldr/sdk/$1'),
      },
      {
        find: /^@aptre\/bldr-sdk\/(.*)$/,
        replacement: path.join(repoRoot, 'bldr/sdk/$1'),
      },
      {
        find: '@aptre/bldr-sdk',
        replacement: path.join(repoRoot, 'bldr/sdk/plugin.ts'),
      },
      {
        find: '@aptre/bldr-react',
        replacement: path.join(repoRoot, 'bldr/web/bldr-react/index.ts'),
      },
      {
        find: '@aptre/bldr',
        replacement: path.join(repoRoot, 'bldr/web/bldr/index.ts'),
      },
    ],
  },
  server: {
    host: '127.0.0.1',
    port: 5181,
    strictPort: true,
    fs: {
      allow: [repoRoot],
    },
  },
})
