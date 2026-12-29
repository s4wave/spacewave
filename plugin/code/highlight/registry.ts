import { Kind } from './kind.js'
import { Grammar, push, type GrammarSpec, type Language } from './language.js'

/** plain draws text with no highlighting. */
export const plain: Language = {
  id: 'text',
  start: {},
  line(text, state, out) {
    push(out, text.length, Kind.Text)
    return state
  },
}

/**
 * Languages finds a language by id, name or file extension. A Grammar compiles
 * when first asked for, so registering one costs nothing until a file needs it.
 */
export class Languages {
  private readonly specs = new Map<string, GrammarSpec>()
  private readonly built = new Map<string, Language>()

  /** add registers a grammar or a ready Language, replacing one of the same name. */
  add(language: GrammarSpec | Language, names: string[] = []): this {
    const spec = 'modes' in language ? language : null
    for (const name of [language.id, ...(spec?.names ?? []), ...names]) {
      if (spec) this.specs.set(name, spec)
      if (spec) this.built.delete(name)
      else this.built.set(name, language as Language)
    }
    return this
  }

  /** get returns a language by name, or plain. */
  get(name: string): Language {
    const key = name.toLowerCase()
    const built = this.built.get(key)
    if (built) return built
    const spec = this.specs.get(key)
    if (!spec) return plain
    const shared = this.built.get(spec.id) ?? new Grammar(spec, (inner) => this.get(inner))
    this.built.set(spec.id, shared).set(key, shared)
    return shared
  }

  /** forPath picks a language from a file's name. */
  forPath(path: string): Language {
    const name = path.slice(path.lastIndexOf('/') + 1).toLowerCase()
    const dot = name.lastIndexOf('.')
    const whole = this.get(name)
    return whole !== plain ? whole : this.get(dot < 0 ? '' : name.slice(dot + 1))
  }
}
