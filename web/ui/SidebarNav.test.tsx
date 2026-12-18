import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'

import { SidebarNav } from './SidebarNav.js'
import { matchSidebar, nextRow, type SidebarGroup } from './sidebar-nav.js'

// groups are a rail with icons and a searchable group without.
const groups: SidebarGroup[] = [
  { key: 'rail', items: [{ key: 'home', label: 'Home', icon: <i /> }] },
  {
    key: 'chats',
    heading: 'Chats',
    search: { label: 'Search chats' },
    items: [
      { key: 'a', label: 'Supplier records' },
      { key: 'b', label: 'Workload summary' },
    ],
  },
]

// ignore stands in for a handler the markup never calls.
const ignore = () => {}

describe('matchSidebar', () => {
  it('keeps labels holding the query, ignoring case', () => {
    // A blank query keeps every item.
    expect(matchSidebar(groups[1]!.items, 'SUMM').map((i) => i.key)).toEqual([
      'b',
    ])
    expect(matchSidebar(groups[1]!.items, '  ')).toHaveLength(2)
  })
})

describe('nextRow', () => {
  it('moves within the rows and stops at the ends', () => {
    // From no focus, down enters at the top and up at the bottom.
    expect(nextRow('ArrowDown', -1, 3)).toBe(0)
    expect(nextRow('ArrowUp', -1, 3)).toBe(2)
    expect(nextRow('ArrowDown', 2, 3)).toBe(2)
    expect(nextRow('End', 0, 3)).toBe(2)
    expect(nextRow('a', 0, 3)).toBeNull()
    expect(nextRow('Home', -1, 0)).toBeNull()
  })
})

describe('SidebarNav', () => {
  it('marks the active row and offers collapse only with its handler', () => {
    // Without onCollapse there are no collapse controls.
    const markup = renderToStaticMarkup(
      <SidebarNav label="Nav" groups={groups} active="b" onPick={ignore} />,
    )
    expect(markup.match(/aria-current="page"/g)).toHaveLength(1)
    expect(markup).not.toContain('Collapse sidebar')
    expect(markup).toContain('Search chats')
  })

  it('folds the group without icons away when collapsed, keeping the rail', () => {
    // The chats group is inert; the rail's row is not inside an inert group.
    const markup = renderToStaticMarkup(
      <SidebarNav
        label="Nav"
        groups={groups}
        collapsed
        onPick={ignore}
        onCollapse={ignore}
      />,
    )
    expect(markup).toMatch(/role="group" aria-label="Chats" inert=""/)
    expect(markup).not.toMatch(/role="group" inert=""/)
    expect(markup).toContain('Expand sidebar')
  })
})
