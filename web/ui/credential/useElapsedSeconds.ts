import { useClock } from '@s4wave/web/hooks/useClock.js'

// elapsedTickMs is how often the elapsed counter re-reads the clock.
const elapsedTickMs = 1000

// useElapsedSeconds returns the whole seconds since the epoch millisecond
// since, re-rendering once a second, or 0 when since is null. It reads the
// wall clock on every tick, so a stalled main thread does not skew the count.
// The clock stops when since becomes null and when the component unmounts.
export function useElapsedSeconds(since: number | null): number {
  const now = useClock(elapsedTickMs, since !== null)
  if (since === null) return 0
  return Math.max(0, Math.floor((now - since) / 1000))
}

// formatElapsed renders whole seconds as "12s" or, from one minute, "4m 05s".
export function formatElapsed(seconds: number): string {
  if (seconds < 60) return `${seconds}s`
  const minutes = Math.floor(seconds / 60)
  const rest = String(seconds % 60).padStart(2, '0')
  return `${minutes}m ${rest}s`
}
