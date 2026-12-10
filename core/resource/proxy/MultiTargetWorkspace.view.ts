type State = {
  conn: { local: string; remote: string }
  readPlane: { local: string; remote: string }
  activeView: string
  localWriters: number
}

export const title =
  'Concurrent multi-target workspace (local + remote daemons)'

const mountSummary = (c: string) =>
  c === 'attached'
    ? 'up'
    : c === 'reconnecting'
      ? 'reconnecting'
      : c === 'connecting'
        ? 'connecting'
        : 'off'

export const state = (v: State) => {
  const l = mountSummary(v.conn.local)
  const r = mountSummary(v.conn.remote)
  if (l === 'off' && r === 'off') return 'No runtimes mounted'
  if (l === 'up' && r === 'off') {
    return v.readPlane.local === 's4db_ro'
      ? 'Local attached (direct read)'
      : 'Local attached (SRPC fallback)'
  }
  if (l === 'off' && r === 'up') return 'Remote attached (SRPC)'
  if (l === 'up' && r === 'up') return 'Local + remote attached'
  if (l === 'reconnecting' && r === 'up')
    return 'Local reconnecting, remote stays up'
  if (l === 'up' && r === 'reconnecting')
    return 'Local stays up, remote reconnecting'
  if (l === 'reconnecting' || r === 'reconnecting') return 'Reconnecting target'
  return 'Connecting target'
}

export const step = (action: string, from: State, to: State) => {
  if (state(from) === state(to)) return null
  return (
    {
      MountTarget: 'mount runtime',
      ConnectSucceed: 'target connected',
      TargetConnectionLost: 'target connection dropped',
      TargetReconnectSucceed: 'target reconnected',
      FallbackLocalToSRPC: 'direct read unavailable, fall back to SRPC',
      UnmountTarget: 'unmount runtime',
    }[action] ?? null
  )
}
