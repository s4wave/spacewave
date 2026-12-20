// The OS host picker's chart: the status a person reads beside the picker,
// with the presses and events that move it. The names match hostStatusLabel
// in os-host.ts.

type Host = {
  list: string
  up: Record<string, string>
  chosen: string
  link: string
  sent: string
}

/** title names the OS host picker's chart. */
export const title = 'OS host picker: choose, connect, lose and retry'

/** state names the status the picker shows, as OSHost.tla's Hint. */
export const state = (v: Host) => {
  if (v.list === 'reading') return 'Reading Devices'
  if (v.list === 'failed') return 'Could not read Devices'
  const others = Object.keys(v.up).filter(
    (d) => d !== v.chosen && v.up[d] === 'ready',
  )
  if (v.chosen === 'none') return others.length ? 'Choose a host' : 'No OS host'
  if (v.up[v.chosen] === 'gone') return 'Host removed'
  if (v.up[v.chosen] === 'offline') return 'Host unavailable'
  if (v.link === 'refused') return 'Host refused'
  if (v.link === 'linked') return 'Connected'
  return 'Connecting'
}

const pressed: Record<string, string> = {
  Choose: 'choose host',
  Retry: 'retry',
  LinkLost: 'link lost',
}

/** step labels an arrow with the press or event behind it. */
export const step = (action: string, from: Host, to: Host) => {
  if (state(from) === state(to)) return null
  if (action === 'Read') return to.list === 'failed' ? 'read failed' : 'read'
  if (action === 'ConnectAnswer')
    return to.link === 'linked' ? 'host answered' : 'host refused'
  if (action === 'Connect') return 'own Device'
  if (action === 'Avail') {
    if (from.chosen !== 'none' && to.up[to.chosen] !== from.up[from.chosen])
      return `host ${to.up[to.chosen]}`
    if (from.chosen === 'none') return 'Device changed'
    return null
  }
  return pressed[action] ?? null
}
