// The sidebar from the person's side: expanded or collapsed, and the
// group's search closed, open, finding rows or finding none.

type Sidebar = { collapsed: boolean; search: string }

/** title names the sidebar's chart. */
export const title = 'Sidebar nav: collapse, expand, search'

/** state names what the person sees. */
export const state = (v: Sidebar) => {
  // Collapsed shows the rail alone; expanded shows the search's state.
  if (v.collapsed) return 'Collapsed'
  if (v.search === 'empty') return 'Search open'
  if (v.search === 'found') return 'Search finds rows'
  if (v.search === 'none') return 'Nothing found'
  return 'Expanded'
}

/** step labels an arrow with the press behind it. */
export const step = (action: string, from: Sidebar, to: Sidebar) => {
  // Draw only arrows that change what the person sees.
  if (state(from) === state(to)) return null
  if (action === 'Close') return 'Escape or close'
  return action.toLowerCase()
}
