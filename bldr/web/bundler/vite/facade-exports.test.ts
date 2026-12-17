import { describe, expect, it } from 'vitest'
import { collectExportNames, generateFacadeModule } from './facade-exports.js'

describe('facade-exports', () => {
  it('collects named, default, re-exported, and transitive export * names', async () => {
    const files: Record<string, string> = {
      '/pkg/index.js': [
        `export const alpha = 1`,
        `export { beta as renamedBeta } from './sub.js'`,
        `export * from './star.js'`,
        `export default function Main() {}`,
      ].join('\n'),
      '/pkg/sub.js': `export const beta = 2\nexport default 'sub-default'\n`,
      '/pkg/star.js': `export const gamma = 3\nexport * from './leaf.js'\nexport default 'star-default'\n`,
      '/pkg/leaf.js': `export function delta() {}\n`,
    }

    const resolveId = async (source: string, importer?: string) => {
      if (source === '@s4wave/web') return '/pkg/index.js'
      if (importer && source.startsWith('./')) {
        return '/pkg/' + source.slice(2)
      }
      return null
    }
    const load = async (id: string) => files[id] ?? null

    const names = await collectExportNames('@s4wave/web', resolveId, load)
    expect(names).toEqual(['alpha', 'default', 'delta', 'gamma', 'renamedBeta'])

    const code = generateFacadeModule(
      '/b/fe/sess1/@bldr-web-pkg/@s4wave/web/index.mjs',
      '@bldr-web-pkg/@s4wave/web/index.mjs',
      names,
    )
    expect(code).toContain('export let alpha = __bldrInit["alpha"]')
    expect(code).toContain('export let delta = __bldrInit["delta"]')
    expect(code).toContain('export let gamma = __bldrInit["gamma"]')
    expect(code).toContain('export let renamedBeta = __bldrInit["renamedBeta"]')
    expect(code).toContain('export { __bldrDefault as default }')
    expect(code).toContain(
      'registerFacade("@bldr-web-pkg/@s4wave/web/index.mjs"',
    )
  })
})
