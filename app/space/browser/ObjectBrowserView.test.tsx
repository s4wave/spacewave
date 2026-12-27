import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import {
  initialBrowserState,
  type BrowserEvent,
  type BrowserScreen,
} from './object-browser.js'
import {
  ObjectBrowserView,
  type ObjectBrowserViewProps,
} from './ObjectBrowserView.js'

// view draws the browser while its first read loads, which leaves the search
// field as the only part under test.
function view(
  conn: BrowserScreen['conn'],
  onEvent: (event: BrowserEvent) => void,
) {
  const tree = [
    { expandedIds: new Set<string>() },
    () => {},
  ] as unknown as ObjectBrowserViewProps['trees']['types']
  return (
    <ObjectBrowserView
      state={initialBrowserState}
      screen={{ view: 'tree', load: 'loading', conn, count: 0 }}
      data={null}
      nameType={(typeId) => typeId}
      typeIcon={() => null}
      trees={{ types: tree, keys: tree }}
      levelActions={{} as ObjectBrowserViewProps['levelActions']}
      writes={{} as ObjectBrowserViewProps['writes']}
      onEvent={onEvent}
      onRetry={() => {}}
      onAdd={() => {}}
    />
  )
}

describe('ObjectBrowserView search', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })
  afterEach(() => {
    cleanup()
    vi.useRealTimers()
  })

  it('holds a draft typed as the connection drops until it returns', () => {
    const onEvent = vi.fn()
    const { rerender } = render(view('up', onEvent))
    fireEvent.change(screen.getByLabelText('Search objects'), {
      target: { value: 'canvas' },
    })

    // The connection drops before the typing rests, so nothing searches.
    rerender(view('down', onEvent))
    act(() => {
      vi.advanceTimersByTime(1000)
    })
    expect(onEvent).not.toHaveBeenCalled()

    // The same draft searches once the connection is back.
    rerender(view('up', onEvent))
    act(() => {
      vi.advanceTimersByTime(1000)
    })
    expect(onEvent).toHaveBeenCalledExactlyOnceWith({
      type: 'search',
      query: 'canvas',
    })
  })
})
