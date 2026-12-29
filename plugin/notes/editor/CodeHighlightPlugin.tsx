import { useEffect } from 'react'
import { useLexicalComposerContext } from '@lexical/react/LexicalComposerContext'

import './code-highlight.css'
import { registerCodeHighlighting } from './code-tokenizer.js'

/** CodeHighlightPlugin registers synchronous spectrum syntax highlighting for code blocks. */
function CodeHighlightPlugin() {
  const [editor] = useLexicalComposerContext()

  useEffect(() => registerCodeHighlighting(editor), [editor])

  return null
}

export default CodeHighlightPlugin
