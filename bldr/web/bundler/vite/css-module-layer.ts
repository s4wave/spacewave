import type { Plugin } from 'vite'

const cssModuleRe = /\.module\.css(?:\?.*)?$/

/**
 * layerCssModules wraps CSS Module stylesheets in `@layer components` so
 * unlayered module rules never beat Tailwind v4's `@layer utilities`.
 */
export function layerCssModules(): Plugin {
  return {
    name: 'spacewave-layer-css-modules',
    enforce: 'pre',
    transform(code, id) {
      if (!cssModuleRe.test(id)) return null
      if (code.includes('@layer ')) return null
      return {
        code: `@layer components {\n${code}\n}\n`,
        map: null,
      }
    },
  }
}
