import { init as initLexer, parse as parseESM } from 'es-module-lexer'

const validIdentifier = /^[A-Za-z_$][A-Za-z0-9_$]*$/

/**
 * collectExportNames walks a module and every transitive `export * from '...'`
 * target, returning the sorted deduplicated list of exported names.
 */
export async function collectExportNames(
  specifier: string,
  resolveId: (source: string, importer?: string) => Promise<string | null>,
  loadTransformedJS: (id: string) => Promise<string | null>,
): Promise<string[]> {
  await initLexer()
  const names = new Set<string>()
  const visited = new Set<string>()

  const visit = async (id: string, isRoot: boolean): Promise<void> => {
    if (visited.has(id)) return
    visited.add(id)
    const code = await loadTransformedJS(id)
    if (!code) return

    const [, exports] = parseESM(code)
    for (const exp of exports) {
      // Follow every `export * from '...'` target transitively.
      if (exp.type === 'reexport-all') {
        const resolved = await resolveId(exp.from, id)
        if (resolved) {
          await visit(resolved, false)
        }
        continue
      }
      if (exp.name === 'default' && !isRoot) continue
      if (exp.name === 'default' || validIdentifier.test(exp.name)) {
        names.add(exp.name)
      }
    }
  }

  const rootId = await resolveId(specifier)
  if (rootId) {
    await visit(rootId, true)
  }
  return [...names].sort()
}

/**
 * generateFacadeModule produces a session-free ES module whose `export let`
 * bindings initialize from shimUrl and can be rebound in place on resync or
 * compiler session replacement.
 */
export function generateFacadeModule(
  shimUrl: string,
  servedPath: string,
  exportNames: readonly string[],
): string {
  const named = exportNames.filter(
    (name) => name !== 'default' && validIdentifier.test(name),
  )
  const lines: string[] = [
    `import { registerFacade } from '@aptre/bldr'`,
    `import * as __bldrInit from ${JSON.stringify(shimUrl)}`,
  ]
  for (const name of named) {
    lines.push(`export let ${name} = __bldrInit[${JSON.stringify(name)}]`)
  }
  lines.push(`let __bldrDefault = __bldrInit.default`)
  lines.push(`export { __bldrDefault as default }`)
  const assignments = [
    ...named.map((name) => `  ${name} = __bldrNext[${JSON.stringify(name)}]`),
    `  __bldrDefault = __bldrNext.default`,
  ]
  lines.push(
    `registerFacade(${JSON.stringify(servedPath)}, ${JSON.stringify([...named, 'default'])}, (__bldrNext) => {`,
    ...assignments,
    `})`,
  )
  return lines.join('\n') + '\n'
}
