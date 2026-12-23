// @vitest-environment node

import { promises as fs } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { afterEach, describe, expect, it } from 'vitest'
import {
  runBuild,
  validateBuildRequest,
  validateGoScriptChunkAssignment,
} from './run-build.js'
import type { BuildRequest } from './rolldown.pb.js'

const dependencyRoot = resolve('bldr/dist/deps')
const temporaryDirectories: string[] = []

async function makeProject(): Promise<{
  root: string
  output: string
  request: (overrides?: Partial<BuildRequest>) => BuildRequest
}> {
  const root = await fs.mkdtemp(join(tmpdir(), 'bldr-rolldown-test-'))
  temporaryDirectories.push(root)
  const output = join(root, 'dist')
  return {
    root,
    output,
    request(overrides = {}) {
      return {
        workingDir: root,
        sourceRoot: root,
        outputRoot: output,
        entrypoints: [{ name: 'main', inputPath: join(root, 'main.ts') }],
        format: 'es',
        platform: 'browser',
        sourcemap: 'none',
        treeShaking: true,
        ...overrides,
      }
    },
  }
}

afterEach(async () => {
  await Promise.all(
    temporaryDirectories
      .splice(0)
      .map((directory) => fs.rm(directory, { recursive: true, force: true })),
  )
})

describe('direct Rolldown/Oxc owner', () => {
  it('resolves source dependencies when the working directory is elsewhere', async () => {
    const project = await makeProject()
    const packageRoot = join(project.root, 'node_modules', 'project-value')
    await fs.mkdir(packageRoot, { recursive: true })
    await fs.writeFile(
      join(packageRoot, 'package.json'),
      JSON.stringify({
        name: 'project-value',
        type: 'module',
        exports: './index.js',
      }),
    )
    await fs.writeFile(
      join(packageRoot, 'index.js'),
      "export const value = 'source-owned-dependency'\n",
    )
    await fs.writeFile(
      join(project.root, 'main.ts'),
      "import { value } from 'project-value'\nimport { z } from 'zod'\nconsole.log(z.string().parse(value))\n",
    )
    const result = await runBuild(
      project.request({ workingDir: project.output }),
      dependencyRoot,
    )
    expect(result.diagnostics ?? []).toEqual([])
    expect(
      await fs.readFile(join(project.output, 'main.js'), 'utf8'),
    ).toContain('source-owned-dependency')
    expect(result.inputs).toContain(
      await fs.realpath(join(packageRoot, 'index.js')),
    )
  })

  it('shares SDK module identity with local imports', async () => {
    const project = await makeProject()
    const distRoot = join(project.root, 'packaged')
    for (const root of [join(project.root, 'bldr'), distRoot]) {
      await fs.mkdir(join(root, 'sdk'), { recursive: true })
      await fs.writeFile(
        join(root, 'sdk', 'plugin.ts'),
        'export const context = {}\n',
      )
    }
    await fs.writeFile(
      join(project.root, 'main.ts'),
      [
        "import { context as publicContext } from '@aptre/bldr-sdk'",
        "import { context as localContext } from './bldr/sdk/plugin.js'",
        'export const same = publicContext === localContext',
      ].join('\n'),
    )
    const result = await runBuild(
      project.request({ bldrDistRoot: distRoot, format: 'cjs' }),
      dependencyRoot,
    )
    expect(result.diagnostics ?? []).toEqual([])
    const loaded = { exports: {} as { same: boolean } }
    const code = await fs.readFile(join(project.output, 'main.js'), 'utf8')
    new Function('module', 'exports', code)(loaded, loaded.exports)
    expect(loaded.exports.same).toBe(true)
    expect(result.inputs).toContain(
      await fs.realpath(join(project.root, 'bldr', 'sdk', 'plugin.ts')),
    )
    expect(result.inputs).not.toContain(join(distRoot, 'sdk', 'plugin.ts'))
  })

  it('resolves cached source bindings from the working module vendor', async () => {
    const project = await makeProject()
    const cachedRoot = join(project.root, 'modcache', 'library')
    const vendorBinding = join(
      project.root,
      'vendor',
      'github.com',
      'example',
      'dep',
      'dep.pb.ts',
    )
    await fs.mkdir(join(cachedRoot, 'api'), { recursive: true })
    await fs.mkdir(join(vendorBinding, '..'), { recursive: true })
    await fs.writeFile(join(project.root, 'go.mod'), 'module example.com/app\n')
    await fs.writeFile(
      join(cachedRoot, 'go.mod'),
      'module github.com/example/library\n',
    )
    await fs.writeFile(
      join(cachedRoot, 'api', 'api.pb.ts'),
      "export { dep } from '@go/github.com/example/dep/dep.pb.js'\n",
    )
    await fs.writeFile(vendorBinding, "export const dep = 'vendored-binding'\n")
    await fs.writeFile(
      join(project.root, 'main.ts'),
      "import { dep } from '@go/github.com/example/library/api/api.pb.js'\nconsole.log(dep)\n",
    )
    const result = await runBuild(
      project.request({ workingDir: project.output, sourceRoot: cachedRoot }),
      dependencyRoot,
    )
    expect(result.diagnostics ?? []).toEqual([])
    expect(
      await fs.readFile(join(project.output, 'main.js'), 'utf8'),
    ).toContain('vendored-binding')
  })

  it('resolves Spacewave imports from the SDK closure when the project has no go.mod', async () => {
    // A Space plugin project has no go.mod and no Spacewave sources; the
    // shipped SDK closure lives under the dist root's vendor tree.
    const project = await makeProject()
    const sourceRoot = join(project.root, 'source')
    const distRoot = join(project.root, 'sdk')
    const closureFile = join(
      distRoot,
      'vendor',
      'github.com',
      's4wave',
      'spacewave',
      'db',
      'volume',
      'volume.pb.ts',
    )
    await fs.mkdir(sourceRoot, { recursive: true })
    await fs.mkdir(join(closureFile, '..'), { recursive: true })
    await fs.writeFile(closureFile, "export const volume = 'sdk-closure'\n")
    await fs.writeFile(
      join(sourceRoot, 'main.ts'),
      "import { volume } from '@go/github.com/s4wave/spacewave/db/volume/volume.pb.js'\nconsole.log(volume)\n",
    )
    const result = await runBuild(
      project.request({
        sourceRoot,
        bldrDistRoot: distRoot,
        entrypoints: [{ name: 'main', inputPath: join(sourceRoot, 'main.ts') }],
      }),
      dependencyRoot,
    )
    expect(result.diagnostics ?? []).toEqual([])
    expect(
      await fs.readFile(join(project.output, 'main.js'), 'utf8'),
    ).toContain('sdk-closure')
  })

  it('keeps the default export of an injected entry', async () => {
    const project = await makeProject()
    await fs.writeFile(
      join(project.root, 'inject.js'),
      `console.log('inject side effect')\n`,
    )
    await fs.writeFile(
      join(project.root, 'main.ts'),
      `export default async function main() {}\n`,
    )
    const result = await runBuild(
      project.request({
        inject: [join(project.root, 'inject.js')],
      }),
      dependencyRoot,
    )
    expect(result.diagnostics ?? []).toEqual([])
    const output = await fs.readFile(join(project.output, 'main.js'), 'utf8')
    expect(output).toContain('inject side effect')
    // The emitted module has a default export in either accepted shape.
    const hasDefault =
      /\bexport\s*\{[^}]*\bas\s+default\b[^}]*\}/.test(output) ||
      /\bexport\s+default\b/.test(output)
    expect(hasDefault).toBe(true)
  })

  it('builds an injected self-executing entry without exports', async () => {
    const project = await makeProject()
    await fs.writeFile(
      join(project.root, 'inject.js'),
      `console.log('inject side effect')\n`,
    )
    await fs.writeFile(
      join(project.root, 'main.ts'),
      `console.log('self executing entry')\n`,
    )
    const result = await runBuild(
      project.request({
        inject: [join(project.root, 'inject.js')],
      }),
      dependencyRoot,
    )
    expect(result.diagnostics ?? []).toEqual([])
    const output = await fs.readFile(join(project.output, 'main.js'), 'utf8')
    expect(output).toContain('inject side effect')
    expect(output).toContain('self executing entry')
  })

  it('tree-shakes unused exports while retaining side effects and virtual modules', async () => {
    const project = await makeProject()
    await fs.writeFile(
      join(project.root, 'side.ts'),
      `export const unused = 1\nconsole.log('side effect')\n`,
    )
    await fs.writeFile(
      join(project.root, 'main.ts'),
      `import './side.js'\nimport { virtualValue } from 'virtual:test'\nconsole.log(virtualValue)\n`,
    )
    const result = await runBuild(
      project.request({
        virtualModules: { 'virtual:test': 'export const virtualValue = 2' },
      }),
      dependencyRoot,
    )
    expect(result.diagnostics ?? []).toEqual([])
    const output = await fs.readFile(join(project.output, 'main.js'), 'utf8')
    expect(output).toContain('side effect')
    expect(output).not.toContain('unused')
    expect(output).toContain('2')
  })

  it('builds CommonJS output with Oxc/Rolldown', async () => {
    const project = await makeProject()
    await fs.writeFile(
      join(project.root, 'main.ts'),
      `module.exports = { value: 3 }\n`,
    )
    const result = await runBuild(
      project.request({ format: 'cjs' }),
      dependencyRoot,
    )
    expect(result.diagnostics).toEqual([])
    expect(
      (result.outputs ?? []).some((output) => output.type === 'javascript'),
    ).toBe(true)
    expect(
      await fs.readFile(join(project.output, 'main.js'), 'utf8'),
    ).toContain('module.exports')
  })

  it('writes dynamic chunks, assets, and external sourcemaps', async () => {
    const project = await makeProject()
    await fs.writeFile(
      join(project.root, 'lazy.ts'),
      `export const lazy = 'loaded'\n`,
    )
    await fs.writeFile(
      join(project.root, 'data.bin'),
      new Uint8Array([1, 2, 3, 4]),
    )
    await fs.writeFile(
      join(project.root, 'main.ts'),
      `import dataURL from './data.bin'\nexport { dataURL }\nexport const load = () => import('./lazy.js')\n`,
    )
    const result = await runBuild(
      project.request({
        codeSplitting: true,
        sourcemap: 'both',
        loaders: { '.bin': 'asset' },
        entryFileNames: 'entries/[name].js',
        chunkFileNames: 'chunks/[name]-[hash].js',
        assetFileNames: 'assets/[name][extname]',
        publicPath: '/static/',
      }),
      dependencyRoot,
    )
    expect(result.diagnostics ?? []).toEqual([])
    const outputs = result.outputs ?? []
    expect(
      outputs.filter((output) => output.type === 'javascript').length,
    ).toBeGreaterThan(1)
    expect(outputs.some((output) => output.type === 'asset')).toBe(true)
    expect(outputs.some((output) => output.type === 'map')).toBe(true)
    expect((result.entrypointOutputs ?? {}).main).toBe('entries/main.js')
    for (const output of outputs) {
      expect(output.path).not.toMatch(/(^|\/|\\)\.\.($|\/|\\)/)
      expect(output.bytes).toBeGreaterThan(0n)
      expect(output.sha256).toMatch(/^[0-9a-f]{64}$/)
    }
    const main = await fs.readFile(
      join(project.output, 'entries/main.js'),
      'utf8',
    )
    expect(main).toContain('sourceMappingURL=data:application/json;base64,')
  })

  it.each(['./does-not-exist.js', 'missing-codec-package/stream.js'])(
    'rejects an unresolved import: %s',
    async (specifier) => {
      const project = await makeProject()
      const importer = join(project.root, 'importer.ts')
      await fs.writeFile(
        join(project.root, 'main.ts'),
        "import './importer.js'\n",
      )
      await fs.writeFile(importer, `import '${specifier}'\n`)
      const result = await runBuild(project.request(), dependencyRoot)
      // The failed build still reports its loaded sources so fixing any of
      // them rebuilds.
      expect(result.inputs).toContain(await fs.realpath(importer))
      const diagnostics = result.diagnostics ?? []
      expect(diagnostics.length).toBeGreaterThan(0)
      expect(
        diagnostics.some((diagnostic) => diagnostic.severity === 'error'),
      ).toBe(true)
      expect(
        diagnostics.some((diagnostic) => (diagnostic.message ?? '').length > 0),
      ).toBe(true)
    },
  )

  it('bundles injected overrides and leaves bare packages external', async () => {
    const project = await makeProject()
    const prelude = join(project.root, 'prelude.js')
    await fs.writeFile(prelude, `console.log('disk')\n`)
    await fs.writeFile(
      join(project.root, 'main.ts'),
      `import value from 'runtime-package/subpath'\nconsole.log(value)\n`,
    )
    const result = await runBuild(
      project.request({
        externalPackages: true,
        external: ['runtime-package'],
        inject: [prelude],
        sourceOverrides: {
          [prelude]: `console.log('override')\n`,
        },
      }),
      dependencyRoot,
    )
    expect(result.diagnostics ?? []).toEqual([])
    const output = await fs.readFile(join(project.output, 'main.js'), 'utf8')
    expect(output).toContain('override')
    expect(output).not.toContain('disk')
    expect(output).toContain('runtime-package/subpath')
    expect(result.entrypointOutputs?.main).toBe('main.js')
    expect(result.inputs).toContain(await fs.realpath(prelude))
  })

  it('requires a global name for IIFE output', () => {
    expect(() => validateBuildRequest({ format: 'iife' })).toThrow(
      /requires global_name/,
    )
  })

  it('reports CSS-bearing graphs for Vite routing without emitting output', async () => {
    const project = await makeProject()
    await fs.writeFile(join(project.root, 'style.css'), `body { color: red }\n`)
    await fs.writeFile(join(project.root, 'main.ts'), `import './style.css'\n`)
    const result = await runBuild(
      project.request({ routeCssImports: true }),
      dependencyRoot,
    )
    expect(result.diagnostics ?? []).toEqual([])
    expect(result.hasCssImports).toBe(true)
    expect(result.outputs ?? []).toEqual([])
  })

  it('rejects CSS loaders before starting Rolldown', () => {
    expect(() => validateBuildRequest({ loaders: { '.css': 'text' } })).toThrow(
      /CSS loader configuration/,
    )
    expect(() => validateBuildRequest({ loaders: { '.txt': 'css' } })).toThrow(
      /CSS loader configuration/,
    )
  })

  it('validates GoScript chunk assignments for split SCCs and chunk cycles', () => {
    const plan = {
      groups: [
        {
          id: 'scc-0',
          depth: 0,
          packages: ['pkg/a', 'pkg/b'],
          dependencies: ['scc-1'],
        },
        {
          id: 'scc-1',
          depth: 1,
          packages: ['pkg/c'],
          dependencies: ['scc-2'],
        },
        {
          id: 'scc-2',
          depth: 2,
          packages: ['pkg/d'],
          dependencies: [],
        },
      ],
    }

    // Valid acyclic assignment keeps SCC together.
    expect(
      validateGoScriptChunkAssignment(plan, (pkg) =>
        pkg === 'pkg/d' ? 'base' : 'app',
      ),
    ).toEqual([])

    // Splitting an SCC across chunks reports split-scc.
    expect(
      validateGoScriptChunkAssignment(plan, (pkg) =>
        pkg === 'pkg/a' ? 'chunk-a' : 'chunk-b',
      ),
    ).toEqual([
      {
        kind: 'split-scc',
        chunks: ['chunk-a', 'chunk-b'],
        packages: ['pkg/a', 'pkg/b'],
      },
    ])

    // Putting scc-0 and scc-2 in one chunk while scc-1 is in another creates a cycle.
    expect(
      validateGoScriptChunkAssignment(plan, (pkg) =>
        pkg === 'pkg/c' ? 'middle' : 'outer',
      ),
    ).toEqual([
      {
        kind: 'chunk-cycle',
        chunks: ['middle', 'outer'],
        packages: [],
      },
    ])
  })

  it('keeps multi-package GoScript SCCs atomic during codeSplitting', async () => {
    const project = await makeProject()
    const goScriptOutputRoot = join(project.root, 'gs-out')
    const goScriptRoot = join(goScriptOutputRoot, '@goscript')
    await fs.mkdir(join(goScriptRoot, 'pkg', 'a'), { recursive: true })
    await fs.mkdir(join(goScriptRoot, 'pkg', 'b'), { recursive: true })
    await fs.writeFile(
      join(goScriptRoot, 'pkg', 'a', 'index.js'),
      `import { bVal } from '../b/index.js'\nexport const aVal = 'a:' + bVal\n`,
    )
    await fs.writeFile(
      join(goScriptRoot, 'pkg', 'b', 'index.js'),
      `export const bVal = 'b'\n`,
    )
    await fs.writeFile(
      join(goScriptOutputRoot, 'goscript-init-plan.json'),
      JSON.stringify({
        groups: [
          {
            id: '0',
            depth: 0,
            packages: ['pkg/a', 'pkg/b'],
            dependencies: [],
          },
        ],
      }),
    )
    await fs.writeFile(
      join(project.root, 'main.ts'),
      `import { aVal } from '@goscript/pkg/a/index.js'\nexport const result = aVal\n`,
    )
    const result = await runBuild(
      project.request({
        codeSplitting: true,
        goscript: { outputRoot: goScriptOutputRoot },
      }),
      dependencyRoot,
    )
    expect(result.diagnostics ?? []).toEqual([])
    const outputs = result.outputs ?? []
    expect(outputs.some((o) => o.path?.includes('goscript-scc-0'))).toBe(true)
  })

  it('resolves ?url asset imports from packages whose exports omit the asset', async () => {
    const project = await makeProject()
    const pkgDir = join(project.root, 'node_modules', 'wasm-reactor-fixture')
    await fs.mkdir(pkgDir, { recursive: true })
    await fs.writeFile(
      join(pkgDir, 'package.json'),
      JSON.stringify({
        name: 'wasm-reactor-fixture',
        version: '1.0.0',
        type: 'module',
        exports: {
          '.': { import: './index.js' },
        },
      }),
    )
    await fs.writeFile(join(pkgDir, 'index.js'), 'export const ok = true\n')
    const wasmBytes = Uint8Array.from([
      0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
    ])
    await fs.writeFile(join(pkgDir, 'reactor.wasm'), wasmBytes)
    await fs.writeFile(
      join(project.root, 'main.ts'),
      "import wasmUrl from 'wasm-reactor-fixture/reactor.wasm?url'\nexport const url = wasmUrl\n",
    )

    const result = await runBuild(
      project.request({
        assetFileNames: 'assets/[name]-[hash][extname]',
      }),
      dependencyRoot,
    )
    expect(result.diagnostics ?? []).toEqual([])
    const outputs = result.outputs ?? []
    const emittedWasm = outputs.find(
      (o) => o.path?.startsWith('assets/reactor-') && o.path?.endsWith('.wasm'),
    )
    expect(emittedWasm).toBeDefined()
    const entryOutput = await fs.readFile(
      join(project.output, 'main.js'),
      'utf8',
    )
    expect(entryOutput).toContain(emittedWasm!.path!)
  })
})
