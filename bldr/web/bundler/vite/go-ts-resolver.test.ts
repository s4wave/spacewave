import { describe, it, expect, beforeAll, afterAll, vi } from 'vitest'
import { mkdtemp, mkdir, writeFile, rm } from 'node:fs/promises'
import path, { join } from 'node:path'
import { tmpdir } from 'node:os'
import { build } from 'vite'
import { buildGoAliases, goTsResolver } from './go-ts-resolver.js'

// moduleId joins a path the way the resolver spells module ids, with forward
// slashes on every platform.
function moduleId(...parts: string[]): string {
  return join(...parts).replaceAll(path.sep, '/')
}

describe('goTsResolver', () => {
  let tmpDir: string
  const localPbTsFile = 'db/volume/volume.pb.ts'

  beforeAll(async () => {
    tmpDir = await mkdtemp(join(tmpdir(), 'go-ts-resolver-'))
    const pkgDir = join(tmpDir, 'vendor', 'github.com/example/pkg')
    const localDir = join(tmpDir, 'db/volume')
    await mkdir(pkgDir, { recursive: true })
    await mkdir(localDir, { recursive: true })
    await writeFile(join(pkgDir, 'types.ts'), 'export const x = 1')
    await writeFile(join(pkgDir, 'hasjs.js'), 'export const y = 2')
    await writeFile(join(pkgDir, 'hasjs.ts'), 'export const y: number = 2')
    await writeFile(join(localDir, 'volume.pb.ts'), 'export const v = 1')
    // Resolver reads the local module path from go.mod so it can map
    // @go/<module>/... imports to project sources instead of vendor.
    await writeFile(
      join(tmpDir, 'go.mod'),
      'module github.com/s4wave/spacewave\n\ngo 1.26\n',
    )
  })

  afterAll(async () => {
    if (tmpDir) {
      await rm(tmpDir, { recursive: true, force: true })
    }
  })

  function createPlugin() {
    const plugin = goTsResolver(tmpDir)
    // resolveId is the only hook the test needs. Bind the hook to a no-op
    // context.
    const resolveId = plugin.resolveId as (
      source: string,
      importer?: string,
    ) => Promise<string | null>
    return resolveId
  }

  it('resolves @go/ .js import to .ts when only .ts exists', async () => {
    const resolveId = createPlugin()
    const result = await resolveId('@go/github.com/example/pkg/types.js')
    expect(result).toBe(
      moduleId(tmpDir, 'vendor', 'github.com/example/pkg/types.ts'),
    )
  })

  it('answers Windows imports with the slash-separated ids Vite uses', async () => {
    // Vite resolves a package entry to D:/repo/web/router/router-context.ts. A
    // relative import must name the same module, or the page gets two copies of
    // it and a provider from one is invisible to a consumer of the other.
    const native = 'D:\\repo\\web\\router\\router-context.ts'
    vi.resetModules()
    vi.doMock('path', () => ({ ...path.win32, default: path.win32 }))
    vi.doMock('node:path', () => ({ ...path.win32, default: path.win32 }))
    const access = async (file: string) => {
      if (file !== native) throw new Error('no such file: ' + file)
    }
    vi.doMock('node:fs/promises', () => ({ access, default: { access } }))
    try {
      const { goTsResolver: windowsResolver } =
        await import('./go-ts-resolver.js')
      const resolveId = windowsResolver('D:\\repo').resolveId as (
        source: string,
        importer?: string,
      ) => Promise<string | null>
      for (const importer of [
        'D:/repo/web/router/router.ts',
        'D:\\repo\\web\\router\\router.ts',
      ]) {
        expect(await resolveId('./router-context.js', importer)).toBe(
          'D:/repo/web/router/router-context.ts',
        )
      }
    } finally {
      vi.doUnmock('path')
      vi.doUnmock('node:path')
      vi.doUnmock('node:fs/promises')
      vi.resetModules()
    }
  })

  it('returns null for non-@go/ imports', async () => {
    const resolveId = createPlugin()
    const result = await resolveId('react')
    expect(result).toBeNull()
  })

  it('returns null for @go/ imports not ending in .js', async () => {
    const resolveId = createPlugin()
    const result = await resolveId('@go/github.com/example/pkg/types.ts')
    expect(result).toBeNull()
  })

  it('returns null when neither .ts nor .js exists in vendor', async () => {
    const resolveId = createPlugin()
    const result = await resolveId('@go/github.com/example/pkg/missing.js')
    expect(result).toBeNull()
  })

  it('resolves to .ts even when .js also exists', async () => {
    const resolveId = createPlugin()
    const result = await resolveId('@go/github.com/example/pkg/hasjs.js')
    // Plugin checks for .ts file existence unconditionally, returns .ts path if it exists
    expect(result).toBe(
      moduleId(tmpDir, 'vendor', 'github.com/example/pkg/hasjs.ts'),
    )
  })

  it('resolves monorepo-local @go imports from the repo root', async () => {
    const resolveId = createPlugin()
    const result = await resolveId(
      '@go/github.com/s4wave/spacewave/db/volume/volume.pb.js',
    )
    expect(result).toBe(moduleId(tmpDir, localPbTsFile))
  })

  it('resolves @go imports against the module containing the importer', async () => {
    const distRoot = await mkdtemp(join(tmpdir(), 'go-ts-dist-'))
    const appRoot = await mkdtemp(join(tmpdir(), 'go-ts-app-'))
    try {
      await writeFile(
        join(distRoot, 'go.mod'),
        'module github.com/example/bldr-dist\n\ngo 1.26\n',
      )
      await writeFile(
        join(appRoot, 'go.mod'),
        'module github.com/example/app\n\ngo 1.26\n',
      )
      const identityDir = join(appRoot, 'identity')
      const vendorDir = join(appRoot, 'vendor', 'github.com/example/dep')
      await mkdir(identityDir, { recursive: true })
      await mkdir(vendorDir, { recursive: true })
      await writeFile(join(identityDir, 'identity.pb.ts'), 'export const i = 1')
      await writeFile(join(vendorDir, 'dep.ts'), 'export const d = 1')

      const plugin = goTsResolver(distRoot, distRoot)
      const resolveId = plugin.resolveId as (
        source: string,
        importer?: string,
      ) => Promise<string | null>
      const importer = join(appRoot, 'forge', 'worker', 'worker.pb.ts')
      expect(
        await resolveId(
          '@go/github.com/example/app/identity/identity.pb.js',
          importer,
        ),
      ).toBe(moduleId(identityDir, 'identity.pb.ts'))
      expect(
        await resolveId('@go/github.com/example/dep/dep.js', importer),
      ).toBe(moduleId(vendorDir, 'dep.ts'))
    } finally {
      await rm(distRoot, { recursive: true, force: true })
      await rm(appRoot, { recursive: true, force: true })
    }
  })

  it('resolves aliased relative .js imports to sibling .ts files', async () => {
    const resolveId = createPlugin()
    const result = await resolveId(
      '../../vendor/github.com/example/pkg/types.js',
      join(tmpDir, 'bldr/example/example-class.tsx'),
    )
    expect(result).toBe(
      moduleId(tmpDir, 'vendor', 'github.com/example/pkg/types.ts'),
    )
  })

  it('resolves project-root-relative vendor .js imports to .ts files', async () => {
    const resolveId = createPlugin()
    const result = await resolveId('vendor/github.com/example/pkg/types.js')
    expect(result).toBe(
      moduleId(tmpDir, 'vendor', 'github.com/example/pkg/types.ts'),
    )
  })

  it('resolves dist vendor @go proto imports through Vite aliases', async () => {
    const sourceRoot = await mkdtemp(join(tmpdir(), 'go-ts-vite-source-'))
    const distRoot = await mkdtemp(join(tmpdir(), 'go-ts-vite-dist-'))
    try {
      await writeFile(
        join(sourceRoot, 'go.mod'),
        'module github.com/example/app\n\ngo 1.26\n',
      )
      const protoDir = join(
        distRoot,
        'vendor',
        'github.com/aperturerobotics/starpc/rpcstream',
      )
      await mkdir(protoDir, { recursive: true })
      await writeFile(
        join(protoDir, 'rpcstream.pb.ts'),
        'export const rpcstreamPacket = 1',
      )
      const entry = join(sourceRoot, 'entry.ts')
      await writeFile(
        entry,
        [
          "import { rpcstreamPacket } from '@go/github.com/aperturerobotics/starpc/rpcstream/rpcstream.pb.js'",
          'export const value = rpcstreamPacket',
        ].join('\n'),
      )

      await expect(
        build({
          configFile: false,
          root: sourceRoot,
          logLevel: 'silent',
          plugins: [goTsResolver(sourceRoot, distRoot)],
          resolve: { alias: buildGoAliases(sourceRoot, distRoot) },
          build: {
            write: false,
            rollupOptions: { input: entry },
          },
        }),
      ).resolves.toBeTruthy()
    } finally {
      await rm(sourceRoot, { recursive: true, force: true })
      await rm(distRoot, { recursive: true, force: true })
    }
  })

  it('resolves package imports of module cache sources from the project', async () => {
    const sourceRoot = await mkdtemp(join(tmpdir(), 'go-ts-modcache-source-'))
    const modCache = await mkdtemp(join(tmpdir(), 'go-ts-modcache-'))
    const prevModCache = process.env.GOMODCACHE
    process.env.GOMODCACHE = modCache
    try {
      await writeFile(
        join(sourceRoot, 'go.mod'),
        'module github.com/example/app\n\ngo 1.26\n\nrequire github.com/example/dep v1.0.0\n',
      )
      const pkgDir = join(sourceRoot, 'node_modules', 'example-pkg')
      await mkdir(pkgDir, { recursive: true })
      await writeFile(
        join(pkgDir, 'package.json'),
        JSON.stringify({
          name: 'example-pkg',
          type: 'module',
          exports: { './enum': './enum.js' },
        }),
      )
      await writeFile(join(pkgDir, 'enum.js'), 'export const kind = 1')
      const depDir = join(modCache, 'github.com/example/dep@v1.0.0/exec')
      await mkdir(depDir, { recursive: true })
      await writeFile(
        join(depDir, 'exec.pb.ts'),
        "export { kind } from 'example-pkg/enum'",
      )
      const entry = join(sourceRoot, 'entry.ts')
      await writeFile(
        entry,
        [
          "import { kind } from '@go/github.com/example/dep/exec/exec.pb.js'",
          'export const value = kind',
        ].join('\n'),
      )

      await expect(
        build({
          configFile: false,
          root: sourceRoot,
          logLevel: 'silent',
          plugins: [goTsResolver(sourceRoot)],
          build: {
            write: false,
            rollupOptions: { input: entry },
          },
        }),
      ).resolves.toBeTruthy()
    } finally {
      if (prevModCache === undefined) delete process.env.GOMODCACHE
      else process.env.GOMODCACHE = prevModCache
      await rm(sourceRoot, { recursive: true, force: true })
      await rm(modCache, { recursive: true, force: true })
    }
  })

  it('prefers app root vendor and falls back to the Bldr dist vendor tree', async () => {
    const sourceRoot = await mkdtemp(join(tmpdir(), 'go-ts-source-'))
    const distRoot = await mkdtemp(join(tmpdir(), 'go-ts-dist-'))
    try {
      await writeFile(
        join(sourceRoot, 'go.mod'),
        'module github.com/example/app\n\ngo 1.26\n',
      )
      const appVendorDir = join(
        sourceRoot,
        'vendor',
        'github.com/aperturerobotics/gizmo/sdk/projection',
      )
      await mkdir(appVendorDir, { recursive: true })
      await writeFile(
        join(appVendorDir, 'projection.pb.ts'),
        'export const projection = 1',
      )
      const vendorDir = join(
        distRoot,
        'vendor',
        'github.com/aperturerobotics/util/pipesock',
      )
      await mkdir(vendorDir, { recursive: true })
      await writeFile(join(vendorDir, 'pipesock.ts'), 'export const pipe = 1')

      const plugin = goTsResolver(sourceRoot, distRoot)
      const resolveId = plugin.resolveId as (
        source: string,
        importer?: string,
      ) => Promise<string | null>
      const appResult = await resolveId(
        '@go/github.com/aperturerobotics/gizmo/sdk/projection/projection.pb.js',
      )
      expect(appResult).toBe(moduleId(appVendorDir, 'projection.pb.ts'))

      const fallbackResult = await resolveId(
        '@go/github.com/aperturerobotics/util/pipesock/pipesock.js',
      )
      expect(fallbackResult).toBe(moduleId(vendorDir, 'pipesock.ts'))

      const vendorRelativeResult = await resolveId(
        'vendor/github.com/aperturerobotics/gizmo/sdk/projection/projection.pb.js',
      )
      expect(vendorRelativeResult).toBe(
        moduleId(appVendorDir, 'projection.pb.ts'),
      )

      const aliases = buildGoAliases(sourceRoot, distRoot)
      expect(aliases).toHaveLength(1)
      expect(String(aliases[0].find)).toBe(
        String(/^@go\/github\.com\/example\/app\/(.*)$/),
      )
      expect(aliases[0].replacement).toBe(join(sourceRoot, '$1'))
    } finally {
      await rm(sourceRoot, { recursive: true, force: true })
      await rm(distRoot, { recursive: true, force: true })
    }
  })
})
