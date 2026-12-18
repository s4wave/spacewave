import { useMemo, useRef, useState } from 'react'

import { cn } from '@s4wave/web/style/utils.js'
import { SearchList, type SearchItem } from '@s4wave/web/ui/SearchList.js'

import type { DocPage } from './types.js'

// DocsSearchProps defines the props for DocsSearch.
interface DocsSearchProps {
  docs: DocPage[]
  onSelect: (doc: DocPage) => void
}

// DocResult is one page as a search result: its title over its summary.
type DocResult = SearchItem & { doc: DocPage }

// searchDocs ranks the pages that hold the query: an exact title first, then
// a title that contains it, then a summary or body that does, each group in
// the docs' own order.
function searchDocs(docs: DocPage[], query: string): DocResult[] {
  const q = query.trim().toLowerCase()
  if (!q) return []
  return docs
    .flatMap((doc, index) => {
      const title = doc.title.toLowerCase()
      const titleMatch = title.includes(q)
      const contentMatch =
        doc.body.toLowerCase().includes(q) ||
        doc.summary.toLowerCase().includes(q)
      if (!titleMatch && !contentMatch) return []
      return [{ doc, index, score: title === q ? 3 : titleMatch ? 2 : 1 }]
    })
    .sort((a, b) => b.score - a.score || a.index - b.index)
    .map(({ doc }) => ({
      key: doc.url,
      label: doc.title,
      detail: doc.summary,
      doc,
    }))
}

// DocsSearch is the docs search field. A query's results float over the
// page under it; focus leaving the field clears the query, so a closed
// search is the field alone.
export function DocsSearch({ docs, onSelect }: DocsSearchProps) {
  const [query, setQuery] = useState('')
  const results = useMemo(() => searchDocs(docs, query), [docs, query])
  const rootRef = useRef<HTMLDivElement>(null)

  // pick opens a page and closes the search.
  const pick = (item: DocResult) => {
    setQuery('')
    const active = document.activeElement
    if (active instanceof HTMLElement && rootRef.current?.contains(active)) {
      active.blur()
    }
    onSelect(item.doc)
  }

  return (
    <div
      ref={rootRef}
      className="relative h-10"
      onBlur={(e) => {
        // Focus moving to the clear press stays inside; anything else closes.
        if (rootRef.current?.contains(e.relatedTarget as Node | null)) return
        setQuery('')
      }}
    >
      <div
        className={cn(
          'absolute inset-x-0 top-0 rounded-lg',
          query.trim() && 'z-50 shadow-lg',
        )}
      >
        <SearchList
          query={query}
          results={results}
          label="Search documentation"
          placeholder="Search docs…"
          hint="Try another word"
          onQuery={setQuery}
          onPick={pick}
        />
      </div>
    </div>
  )
}
