// takeWorldWriteFault consumes one injected World write failure.
//
// Browser tests set globalThis.__swWorldWriteFaults to N to fail the page's
// next N World operations before they reach the transport, as a dropped
// link would. Only development builds honor it: see isDevBuild.
export function takeWorldWriteFault(): Error | null {
  if (!isDevBuild()) return null
  const g = globalThis as { __swWorldWriteFaults?: number }
  const left = g.__swWorldWriteFaults ?? 0
  if (left <= 0) return null
  g.__swWorldWriteFaults = left - 1
  return new Error('injected World write failure')
}

// isDevBuild reports whether the bundler marked this a development build.
// Vite replaces process.env.NODE_ENV with a literal, 'production' in a
// release, which lets the minifier drop the fault path. A bundle without
// that define has no process global in the browser, so the read throws and
// faults stay off.
function isDevBuild(): boolean {
  try {
    return process.env.NODE_ENV !== 'production'
  } catch {
    return false
  }
}
