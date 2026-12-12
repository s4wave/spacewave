import {
  useCallback,
  useEffect,
  useMemo,
  useState,
  type ReactNode,
} from 'react'

import {
  DocumentTitleContext,
  brandTitle,
  type DocumentTitleCandidate,
} from './document-title-context.js'

export type {
  DocumentTitleParts,
  UseDocumentTitleOptions,
} from './document-title-context.js'

// DocumentTitleProvider is the only component that writes document.title.
export function DocumentTitleProvider({
  children,
  enabled = true,
}: {
  children: ReactNode
  enabled?: boolean
}) {
  const [candidates, setCandidates] = useState(
    () => new Map<string, DocumentTitleCandidate>(),
  )
  const update = useCallback(
    (id: string, candidate: DocumentTitleCandidate | null) => {
      setCandidates((current) => {
        const existing = current.get(id)
        if (
          existing?.priority === candidate?.priority &&
          existing?.title === candidate?.title
        ) {
          return current
        }
        if (!existing && !candidate) return current

        const next = new Map(current)
        if (candidate) next.set(id, candidate)
        else next.delete(id)
        return next
      })
    },
    [],
  )
  const value = useMemo(() => ({ update }), [update])
  const title = useMemo(() => {
    let selected: DocumentTitleCandidate | undefined
    for (const candidate of candidates.values()) {
      if (!selected || candidate.priority > selected.priority) {
        selected = candidate
      }
    }
    return selected?.title ?? brandTitle
  }, [candidates])

  useEffect(() => {
    if (!enabled) return
    document.title = title
  }, [title, enabled])

  return (
    <DocumentTitleContext.Provider value={value}>
      {children}
    </DocumentTitleContext.Provider>
  )
}
