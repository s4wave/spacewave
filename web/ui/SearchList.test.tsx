import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'

import { matchItems } from './search-list.js'
import { SearchList } from './SearchList.js'

// ignore stands in for a handler the markup never calls.
const ignore = () => {}

describe('SearchList', () => {
  it('matches labels ignoring case and suggests the first few', () => {
    // A query filters; an empty one keeps the first `rest` items.
    const items = ['Alpha', 'beta', 'Gamma'].map((label) => ({
      key: label,
      label,
    }))
    expect(matchItems(items, 'A').map((i) => i.key)).toEqual([
      'Alpha',
      'beta',
      'Gamma',
    ])
    expect(matchItems(items, 'gam').map((i) => i.key)).toEqual(['Gamma'])
    expect(matchItems(items, ' ', 2)).toHaveLength(2)
  })

  it('says a query found nothing and how to widen it', () => {
    // No results for a typed query is a status, not an empty list.
    const markup = renderToStaticMarkup(
      <SearchList
        query="zzz"
        results={[]}
        label="Search sessions"
        onQuery={ignore}
        onPick={ignore}
      />,
    )
    expect(markup).toContain('role="status"')
    expect(markup).toContain('No results found')
    expect(markup).not.toContain('role="listbox"')
  })
})
