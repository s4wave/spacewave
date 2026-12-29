import { Languages } from '../registry.js'
import { blood } from './blood.js'
import { cpp, css, go, proto, python, rust, shell, sql, typescript } from './clike.js'
import { diff, html, json, markdown, org, tla, toml, yaml } from './markup.js'

/** languages holds the languages Spacewave ships. */
export const languages = new Languages()
for (const spec of [blood, typescript, go, rust, cpp, proto, css, sql, python, shell, json, yaml, toml, html, markdown, org, diff, tla]) {
  languages.add(spec)
}
