// The filter chips: which chip is on, and what the table under them shows.

type Filters = {
  on: string
  recs: Record<string, number>
  rows: number
}

export const title = 'TableFilters: the chip on and the rows it keeps'

const chips: Record<string, string> = {
  all: 'All',
  open: 'Open',
  done: 'Done',
}

// state draws two regions: the chip on, and the table's rows or placeholder.
export const state = (v: Filters) => {
  let table = 'rows'
  if (v.rows === 0)
    table = v.on === 'all' ? 'No rows' : 'No rows match the filter'
  return { Chip: chips[v.on] ?? v.on, Table: table }
}

export const step = (action: string, from: Filters, to: Filters) => {
  if (JSON.stringify(state(from)) === JSON.stringify(state(to))) return null
  if (action === 'Press') return `presses ${chips[to.on] ?? to.on}`
  if (action === 'Changed') return 'another writer changes the records'
  return null
}
