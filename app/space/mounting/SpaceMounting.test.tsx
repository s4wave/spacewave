import { afterEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, render, screen } from '@testing-library/react'

import { SpaceMounting, SpaceMountingHost } from './SpaceMounting.js'

// exits holds the resolvers of pending field exits, oldest first.
const exits: (() => void)[] = []
const starts = vi.fn()

vi.mock('./field.js', () => ({
  startSpaceMountingField: () => {
    starts()
    return {
      exit: () => new Promise<void>((resolve) => exits.push(resolve)),
      dispose: () => {},
    }
  },
}))

// Layer renders one of two loading branches or the content, as the shared
// object and Space world layers do on a real route.
function Layer({ step }: { step: 'so' | 'world' | 'ready' }) {
  if (step === 'so') return <SpaceMounting onBack={() => {}} />
  if (step === 'world') return <SpaceMounting onBack={() => {}} />
  return <p>content</p>
}

describe('SpaceMountingHost', () => {
  afterEach(() => {
    cleanup()
    exits.length = 0
    starts.mockClear()
  })

  it('keeps one field across loading layers and exits onto the content', async () => {
    const view = render(
      <SpaceMountingHost>
        <Layer step="so" />
      </SpaceMountingHost>,
    )
    const field = screen.getByRole('status', { name: 'Opening space' })

    view.rerender(
      <SpaceMountingHost>
        <Layer step="world" />
      </SpaceMountingHost>,
    )
    expect(screen.getByRole('status')).toBe(field)
    expect(starts).toHaveBeenCalledTimes(1)
    expect(exits).toHaveLength(0)

    view.rerender(
      <SpaceMountingHost>
        <Layer step="ready" />
      </SpaceMountingHost>,
    )
    // The content renders beneath while the exit runs.
    expect(screen.getByText('content')).toBeTruthy()
    expect(screen.getByRole('status')).toBe(field)
    expect(exits).toHaveLength(1)

    await act(async () => exits[0]())
    expect(screen.queryByRole('status')).toBeNull()
  })

  it('shows nothing when no branch is loading', () => {
    render(
      <SpaceMountingHost>
        <Layer step="ready" />
      </SpaceMountingHost>,
    )
    expect(screen.queryByRole('status')).toBeNull()
    expect(starts).not.toHaveBeenCalled()
  })
})
