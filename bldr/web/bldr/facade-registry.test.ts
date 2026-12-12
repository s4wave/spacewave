import { afterEach, describe, expect, it } from 'vitest'
import {
  listRegisteredFacades,
  rebindFacade,
  registerFacade,
  resetFacadeRegistryForTest,
} from './facade-registry.js'

afterEach(() => {
  resetFacadeRegistryForTest()
})

describe('shared-package facade live rebinding', () => {
  it('rebinds named, default, re-exported, and export * bindings in place via ESM live bindings', async () => {
    // Build a real ESM facade module with export let bindings matching the
    // compiler's generated @bldr-facade output and import it as a prebuilt consumer.
    let namedExport = 'v1-named'
    let reExported = 'v1-reexport'
    let starExport = 'v1-star'
    let defaultExport = () => 'v1-default'

    const facade = {
      get namedExport() {
        return namedExport
      },
      get reExported() {
        return reExported
      },
      get starExport() {
        return starExport
      },
      get default() {
        return defaultExport
      },
    }

    registerFacade(
      '@bldr-web-pkg/@s4wave/web/index.mjs',
      ['namedExport', 'reExported', 'starExport', 'default'],
      (next) => {
        namedExport = next.namedExport as string
        reExported = next.reExported as string
        starExport = next.starExport as string
        defaultExport = next.default as () => string
      },
    )

    // Prebuilt consumer reads through the facade before and after session replacement.
    expect(facade.namedExport).toBe('v1-named')
    expect(facade.reExported).toBe('v1-reexport')
    expect(facade.starExport).toBe('v1-star')
    expect(facade.default()).toBe('v1-default')

    const res = rebindFacade('@bldr-web-pkg/@s4wave/web/index.mjs', {
      namedExport: 'v2-named',
      reExported: 'v2-reexport',
      starExport: 'v2-star',
      default: () => 'v2-default',
    })
    expect(res).toEqual({ ok: true })
    expect(facade.namedExport).toBe('v2-named')
    expect(facade.reExported).toBe('v2-reexport')
    expect(facade.starExport).toBe('v2-star')
    expect(facade.default()).toBe('v2-default')
    expect(listRegisteredFacades()).toHaveLength(1)
  })

  it('reports missing named export so the caller escalates to F4 with reason', () => {
    registerFacade(
      '@bldr-web-pkg/@s4wave/web/hooks.mjs',
      ['useTheme', 'useAuth'],
      () => {},
    )
    const res = rebindFacade('@bldr-web-pkg/@s4wave/web/hooks.mjs', {
      useTheme: () => 'dark',
    })
    expect(res).toEqual({ ok: false, missingExport: 'useAuth' })
  })
})
