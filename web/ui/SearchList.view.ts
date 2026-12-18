// The search list from the person's side: suggestions under an empty
// field, results for a query, and the empty result.

type List = { query: string; found: number; at: number }

/** title names the search list's chart. */
export const title = 'Search list: type, point, pick, clear'

/**
 * state names what the person sees: the suggestions or the results, the
 * empty result, or nothing to suggest.
 */
export const state = (v: List) => {
  // A typed query reads as results; an empty one as suggestions.
  if (v.query === 'typed') return v.found ? 'Results' : 'No results found'
  return v.found ? 'Suggestions' : 'Empty field'
}

/** step labels an arrow with the press behind it. */
export const step = (action: string, from: List, to: List) => {
  // Draw only arrows that change what the person sees.
  if (state(from) === state(to)) return null
  if (action === 'Type') return 'types'
  if (action === 'Clear') return 'Escape or clear'
  return null
}
