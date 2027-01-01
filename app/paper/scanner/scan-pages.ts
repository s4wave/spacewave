import type { ScannedPage } from '@s4wave/sdk/paper/paper.js'

/** ScanPage is a scanned page with the address of its picture. */
export interface ScanPage extends ScannedPage {
  id: number
  url: string
}

/** ScanPages is the document being scanned. */
export interface ScanPages {
  pages: ScanPage[]
  // scan is the running scan. replace is the page its first page takes the
  // place of.
  scan?: { replace?: number }
  // error is why the last scan failed.
  error?: string
}

/** ScanPagesAction changes the document. */
export type ScanPagesAction =
  | { type: 'start'; replace?: number }
  | { type: 'page'; page: ScanPage }
  | { type: 'end'; error?: string }
  | { type: 'remove'; id: number }

/**
 * scanPagesReducer adds pages in order. A page scanned again stays until its
 * replacement arrives, so a failed scan loses nothing.
 */
export function scanPagesReducer(
  state: ScanPages,
  action: ScanPagesAction,
): ScanPages {
  switch (action.type) {
    case 'start':
      return { pages: state.pages, scan: { replace: action.replace } }
    case 'page': {
      const at = state.pages.findIndex((p) => p.id === state.scan?.replace)
      return {
        ...state,
        pages:
          at < 0
            ? [...state.pages, action.page]
            : state.pages.with(at, action.page),
        scan: state.scan && {},
      }
    }
    case 'end':
      return { pages: state.pages, error: action.error }
    case 'remove':
      return {
        ...state,
        pages: state.pages.filter((p) => p.id !== action.id),
      }
  }
}
