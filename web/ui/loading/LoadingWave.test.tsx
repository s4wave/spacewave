import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { LoadingWave } from './LoadingWave.js'

// NOW is the frozen wall clock the line's counter reads.
const NOW = Date.UTC(2026, 11, 17, 12)

describe('LoadingWave', () => {
  afterEach(() => vi.useRealTimers())

  it('counts the time since the work started in its two largest units', () => {
    // Freeze the clock, then start the work at each distance before it.
    vi.useFakeTimers({ now: NOW })
    const line = (seconds: number) =>
      renderToStaticMarkup(
        <LoadingWave label="Running" since={NOW - seconds * 1000} />,
      )
    expect(line(12.9)).toContain('>12s<')
    expect(line(64)).toContain('>1m 4s<')
    expect(line(3720)).toContain('>1h 2m<')
  })

  it('shows the label alone without a start', () => {
    // Only the label is announced; no counter renders.
    const markup = renderToStaticMarkup(<LoadingWave label="Thinking" />)
    expect(markup).toContain('role="status"')
    expect(markup).toContain('Thinking')
    expect(markup).not.toContain('tabular-nums')
  })
})
