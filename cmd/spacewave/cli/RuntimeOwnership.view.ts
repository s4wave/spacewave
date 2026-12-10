type State = {
  daemon: string
  desktop: string
  writers: number
  readers: number
  bannerShown: boolean
  statusAccurate: boolean
}

export const title = 'Shared daemon and attach-first desktop (no yield or reclaim)'

export const state = (v: State) => {
  if (v.daemon === 'crashed') return 'Daemon crashed on reclaim'
  if (v.desktop === 'handed_off') return 'Desktop sees false handoff banner'
  if (v.daemon === 'stopped' && v.desktop === 'closed') {
    return 'Idle (no daemon, window closed)'
  }
  if (v.daemon === 'running' && v.desktop === 'closed') {
    return 'Daemon running (CLI / background)'
  }
  if (v.daemon === 'running' && v.desktop === 'attached') {
    return 'Daemon running, desktop attached'
  }
  if (v.daemon === 'stopped' && v.desktop === 'reconnecting') {
    return 'Daemon restarting, desktop watching socket'
  }
  return `${v.daemon} / ${v.desktop}`
}

export const step = (action: string, from: State, to: State) => {
  if (state(from) === state(to)) return null
  return (
    {
      StartDaemon:
        from.desktop === 'reconnecting'
          ? 'daemon restarts, fsnotify reattaches'
          : 'start daemon (CLI or service)',
      OpenDesktop:
        from.daemon === 'running'
          ? 'open desktop (attach)'
          : 'open desktop (autostart + attach)',
      CloseDesktop: 'close window (daemon stays up)',
      StopOrRestartDaemon:
        from.desktop === 'attached'
          ? 'daemon stops or restarts'
          : 'daemon stops (idle or stop)',
      LegacyStartServe: 'start serve (mute-switch sets handoff)',
      LegacyAttachDesktop: 'attach desktop',
      LegacyClickReclaim: 'click Reclaim runtime',
    }[action] ?? null
  )
}
