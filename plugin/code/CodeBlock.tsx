import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { LuCheck, LuCopy } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'

import { languages } from './highlight/languages/index.js'
import { codeBlockHtml } from './static/html.js'
import { spectrum } from './theme.js'
import './view/view.css'

// CodeBlockProps are the props for CodeBlock.
export interface CodeBlockProps {
  code: string
  language?: string
  className?: string
}

/**
 * CodeBlock renders highlighted code synchronously in the spectrum palette
 * with a copy button. Unknown languages render as plain escaped text inside
 * the same code frame.
 */
export function CodeBlock({ code, language, className }: CodeBlockProps) {
  // Highlight synchronously so code blocks never flash unstyled text.
  const html = useMemo(
    () => codeBlockHtml(code, languages.get(language || 'text'), spectrum),
    [code, language],
  )

  // Reset the copied indicator after a brief delay and clear on unmount.
  const [copied, setCopied] = useState(false)
  const copyTimer = useRef<ReturnType<typeof setTimeout>>(undefined)
  useEffect(() => {
    return () => clearTimeout(copyTimer.current)
  }, [])

  // Copy raw code text to the clipboard and show brief confirmation state.
  const handleCopy = useCallback(() => {
    void navigator.clipboard.writeText(code)
    setCopied(true)
    clearTimeout(copyTimer.current)
    copyTimer.current = setTimeout(() => setCopied(false), 1500)
  }, [code])

  return (
    <div className={cn('group/code relative', className)}>
      <button
        type="button"
        onClick={handleCopy}
        className={cn(
          'absolute top-2.5 right-2.5 z-10 flex size-7 items-center justify-center rounded-md transition-all',
          'opacity-0 group-hover/code:opacity-100',
          copied
            ? 'bg-brand/20 text-brand'
            : 'bg-foreground/5 text-foreground-alt/60 hover:bg-foreground/10 hover:text-foreground-alt',
        )}
        title="Copy code"
      >
        {copied ? (
          <LuCheck className="size-3.5" />
        ) : (
          <LuCopy className="size-3.5" />
        )}
      </button>

      <div dangerouslySetInnerHTML={{ __html: html }} />
    </div>
  )
}
