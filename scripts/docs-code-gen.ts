// Highlights every docs code fence at build time with codeBlockHtml so the app
// bundle carries the prerendered HTML instead of running highlighting per page.

import { readFile, writeFile } from 'node:fs/promises'

import { Glob } from 'bun'
import Markdown from 'markdown-to-jsx'
import { createElement, type ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'

import {
  codeFenceKey,
  readCodeFence,
  type CodeFence,
} from '../app/docs/code-fence.js'
import { codeBlockHtml, spectrum } from '../plugin/code/html.js'
import { languages } from '../plugin/code/languages.js'

const contentDir = new URL('../app/docs/content/', import.meta.url).pathname

// Collect fences with the same markdown parser and reader the docs render with.
const fences = new Map<string, CodeFence>()
const collect = ({ children }: { children?: ReactNode }) => {
  const fence = readCodeFence(children)
  if (fence) fences.set(codeFenceKey(fence), fence)
  return null
}
const paths = Array.from(new Glob('**/*.md').scanSync(contentDir)).sort()
for (const path of paths) {
  const raw = await readFile(contentDir + path, 'utf-8')
  renderToStaticMarkup(
    createElement(Markdown, { options: { overrides: { pre: collect } } }, raw),
  )
}

// Highlight every collected fence synchronously in the spectrum palette.
const highlights = Array.from(fences.values(), (fence) => ({
  ...fence,
  html: codeBlockHtml(fence.code, languages.get(fence.lang), spectrum),
}))
await writeFile(
  new URL('../app/docs/code-highlight.generated.json', import.meta.url),
  JSON.stringify(highlights, null, 2) + '\n',
)
