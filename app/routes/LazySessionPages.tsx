import { lazy } from 'react'

export const LazySessionPages = lazy(async () => {
  const { SessionPages } = await import('./SessionPages.js')
  return { default: SessionPages }
})
