import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { resourceOf } from '@aptre/bldr-sdk/hooks/index.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import type { WatchKeepLinkedCopiesResponse } from '@s4wave/sdk/session/session.pb.js'
import { SessionContext } from '@s4wave/web/contexts/resource-contexts.js'

import { keepFullCopyIdle } from './keep-full-copy.js'
import {
  DriveKeepFullCopy,
  KeepFullCopySwitch,
  KeepFullCopyView,
} from './KeepFullCopy.js'

const h = vi.hoisted(() => ({
  spaceId: 'space-1',
  spaces: null as Array<{
    entry?: { source?: string; ref?: { providerResourceRef?: { id: string } } }
  }> | null,
}))

vi.mock('@s4wave/app/system/useSystemStatus.js', () => ({
  useWatchSpacesList: () => h.spaces,
}))

vi.mock('@s4wave/web/contexts/space-container-context.js', () => ({
  SpaceContainerContext: { useContextSafe: () => ({ spaceId: h.spaceId }) },
}))

// Deferred is a save the test settles by hand, landing at a revision.
interface Deferred {
  promise: Promise<{ revision: bigint }>
  resolve: (revision: number) => void
  reject: (err: Error) => void
}

// deferred builds a Deferred.
function deferred(): Deferred {
  let resolve!: (revision: number) => void
  let reject!: (err: Error) => void
  const promise = new Promise<{ revision: bigint }>((res, rej) => {
    resolve = (revision) => res({ revision: BigInt(revision) })
    reject = rej
  })
  return { promise, resolve, reject }
}

// FakeSession stands in for a local session: its watch yields what the test
// pushes, and each save returns a promise the test settles.
class FakeSession {
  private queue: WatchKeepLinkedCopiesResponse[] = []
  private wake: (() => void) | null = null
  saves: Array<{ keep: boolean; d: Deferred }> = []
  watches = 0

  // push sends a stored value at a revision on the watch, as the Go watch
  // does on change.
  push(keep: boolean, revision = 0) {
    this.queue.push({ keep, revision: BigInt(revision) })
    this.wake?.()
  }

  watchKeepLinkedCopies(signal?: AbortSignal) {
    this.watches++
    return this.stream(signal)
  }

  // stream yields each pushed value until signal aborts.
  private async *stream(signal?: AbortSignal) {
    while (!signal?.aborted) {
      const next = this.queue.shift()
      if (next) {
        yield next
        continue
      }
      await new Promise<void>((resolve) => {
        this.wake = resolve
        signal?.addEventListener('abort', () => resolve(), { once: true })
      })
      this.wake = null
    }
  }

  setKeepLinkedCopies(keep: boolean) {
    const d = deferred()
    this.saves.push({ keep, d })
    return d.promise
  }
}

// renderSwitch draws the session-backed switch under fake.
function renderSwitch(fake: FakeSession) {
  const session = resourceOf({
    value: fake as unknown as Session,
    loading: false,
    error: null,
    retry: () => {},
  })
  return render(
    <SessionContext.Provider resource={session}>
      <KeepFullCopySwitch />
    </SessionContext.Provider>,
  )
}

// drawn reads the drawn state.
function drawn() {
  return screen
    .getByTestId('keep-full-copy')
    .querySelector('[data-state]')
    ?.getAttribute('data-state')
}

// sw returns the switch control.
function sw() {
  return screen.getByRole<HTMLButtonElement>('switch', {
    name: 'Keep a full copy',
  })
}

// hint reads the switch's words.
function hint() {
  return screen.getByTestId('keep-full-copy-hint').textContent
}

afterEach(() => {
  cleanup()
})

describe('KeepFullCopyView', () => {
  it('draws the switch disabled while the setting loads', () => {
    render(<KeepFullCopyView state={null} onPress={() => {}} />)
    expect(drawn()).toBe('loading')
    expect(sw().disabled).toBe(true)
    expect(sw().getAttribute('aria-checked')).toBe('false')
    expect(hint()).toBe('Checking this Device')
  })

  it('draws off and on with the press that flips each', async () => {
    const onPress = vi.fn()
    const { rerender } = render(
      <KeepFullCopyView state={keepFullCopyIdle(false)} onPress={onPress} />,
    )
    expect(drawn()).toBe('off')
    expect(hint()).toBe('This Device fetches files when opened')
    expect(sw().getAttribute('aria-checked')).toBe('false')
    await userEvent.click(sw())
    expect(onPress).toHaveBeenLastCalledWith('keepOn')

    rerender(
      <KeepFullCopyView state={keepFullCopyIdle(true)} onPress={onPress} />,
    )
    expect(drawn()).toBe('on')
    expect(hint()).toBe('This Device keeps a full copy')
    expect(sw().getAttribute('aria-checked')).toBe('true')
    await userEvent.click(sw())
    expect(onPress).toHaveBeenLastCalledWith('keepOff')
    expect(screen.queryByTestId('keep-full-copy-retry')).toBeNull()
  })

  it('shows the requested value and offers nothing while saving', async () => {
    const onPress = vi.fn()
    render(
      <KeepFullCopyView
        state={{ keep: false, sw: 'saving', target: true }}
        onPress={onPress}
      />,
    )
    expect(drawn()).toBe('turning-on')
    expect(hint()).toBe('Turning on')
    expect(sw().getAttribute('aria-checked')).toBe('true')
    expect(sw().getAttribute('aria-busy')).toBe('true')
    expect(sw().disabled).toBe(true)
    await userEvent.click(sw())
    expect(onPress).not.toHaveBeenCalled()
  })

  it('shows the stored value with Retry after a failed write', async () => {
    const onPress = vi.fn()
    render(
      <KeepFullCopyView
        state={{ keep: false, sw: 'failed', target: true }}
        onPress={onPress}
      />,
    )
    expect(drawn()).toBe('failed')
    expect(screen.getByRole('alert')).toBe(screen.getByTestId('keep-full-copy'))
    expect(hint()).toBe('Could not save the setting')
    expect(sw().getAttribute('aria-checked')).toBe('false')
    await userEvent.click(screen.getByTestId('keep-full-copy-retry'))
    expect(onPress).toHaveBeenLastCalledWith('retry')
    await userEvent.click(sw())
    expect(onPress).toHaveBeenLastCalledWith('keepOn')
  })
})

describe('KeepFullCopySwitch', () => {
  let fake: FakeSession

  beforeEach(() => {
    fake = new FakeSession()
  })

  it('turns the copy on and off through the session', async () => {
    renderSwitch(fake)
    expect(drawn()).toBe('loading')
    act(() => fake.push(false, 0))
    await waitFor(() => expect(drawn()).toBe('off'))

    // Turn on: saving until the write returns, then on.
    await userEvent.click(sw())
    expect(drawn()).toBe('turning-on')
    expect(fake.saves.map((s) => s.keep)).toEqual([true])
    await act(async () => fake.saves[0].d.resolve(1))
    await waitFor(() => expect(drawn()).toBe('on'))

    // The watch confirms the stored value; the switch stays on.
    act(() => fake.push(true, 1))
    await waitFor(() => expect(sw().getAttribute('aria-checked')).toBe('true'))
    expect(drawn()).toBe('on')

    // Turn off.
    await userEvent.click(sw())
    expect(drawn()).toBe('turning-off')
    expect(fake.saves.map((s) => s.keep)).toEqual([true, false])
    await act(async () => fake.saves[1].d.resolve(2))
    await waitFor(() => expect(drawn()).toBe('off'))
    expect(fake.watches).toBe(1)
  })

  it('keeps the stored value on a failed write and retries it', async () => {
    renderSwitch(fake)
    act(() => fake.push(false, 0))
    await waitFor(() => expect(drawn()).toBe('off'))

    await userEvent.click(sw())
    await act(async () => fake.saves[0].d.reject(new Error('disk full')))
    await waitFor(() => expect(drawn()).toBe('failed'))
    expect(sw().getAttribute('aria-checked')).toBe('false')
    expect(hint()).toBe('Could not save the setting')

    await userEvent.click(screen.getByTestId('keep-full-copy-retry'))
    expect(drawn()).toBe('turning-on')
    expect(fake.saves.map((s) => s.keep)).toEqual([true, true])
    await act(async () => fake.saves[1].d.resolve(1))
    await waitFor(() => expect(drawn()).toBe('on'))
    expect(screen.queryByTestId('keep-full-copy-retry')).toBeNull()
  })

  it('follows another session and lets the pending write land last', async () => {
    renderSwitch(fake)
    act(() => fake.push(false, 0))
    await waitFor(() => expect(drawn()).toBe('off'))

    // Another session turns it on while the switch rests.
    act(() => fake.push(true, 1))
    await waitFor(() => expect(drawn()).toBe('on'))

    // This switch turns it off; another session flips it twice meanwhile.
    await userEvent.click(sw())
    expect(drawn()).toBe('turning-off')
    act(() => fake.push(false, 2))
    act(() => fake.push(true, 3))
    await waitFor(() => expect(sw().getAttribute('aria-checked')).toBe('false'))
    expect(drawn()).toBe('turning-off')

    // The write lands last, at revision 4, and shows off although the watch
    // still reports revision 3's on.
    await act(async () => fake.saves[0].d.resolve(4))
    await waitFor(() => expect(drawn()).toBe('off'))
    act(() => fake.push(false, 4))
    await waitFor(() => expect(drawn()).toBe('off'))

    // A later change from another session shows at once.
    act(() => fake.push(true, 5))
    await waitFor(() => expect(drawn()).toBe('on'))
  })

  it('shows a later session over a write the watch already passed', async () => {
    renderSwitch(fake)
    act(() => fake.push(false, 0))
    await waitFor(() => expect(drawn()).toBe('off'))

    // The write stores on at revision 1; another session turns it off at
    // revision 2 before the write's answer arrives.
    await userEvent.click(sw())
    act(() => fake.push(true, 1))
    act(() => fake.push(false, 2))
    await act(async () => fake.saves[0].d.resolve(1))
    await waitFor(() => expect(drawn()).toBe('off'))
    expect(hint()).toBe('This Device fetches files when opened')
  })
})

describe('DriveKeepFullCopy', () => {
  beforeEach(() => {
    h.spaceId = 'space-1'
    h.spaces = null
  })

  // listed lists the Space with source.
  function listed(source: string) {
    h.spaces = [
      {
        entry: { source: 'created', ref: { providerResourceRef: { id: 'x' } } },
      },
      { entry: { source, ref: { providerResourceRef: { id: 'space-1' } } } },
    ]
  }

  // renderDrive draws the Drive's switch for a session.
  function renderDrive(providerId: string, linker: boolean) {
    const session = resourceOf({
      value: new FakeSession() as unknown as Session,
      loading: false,
      error: null,
      retry: () => {},
    })
    return render(
      <SessionContext.Provider resource={session}>
        <DriveKeepFullCopy providerId={providerId} linker={linker} />
      </SessionContext.Provider>,
    )
  }

  it('draws the switch for a Space the local account replicates', () => {
    listed('created')
    renderDrive('local', false)
    expect(screen.queryByTestId('keep-full-copy')).not.toBeNull()
  })

  it('draws nothing for a joined Space, the linker, a cloud session or a loading list', () => {
    renderDrive('local', false)
    expect(screen.queryByTestId('keep-full-copy')).toBeNull()
    cleanup()

    listed('shared')
    renderDrive('local', false)
    expect(screen.queryByTestId('keep-full-copy')).toBeNull()
    cleanup()

    listed('created')
    renderDrive('local', true)
    expect(screen.queryByTestId('keep-full-copy')).toBeNull()
    cleanup()

    renderDrive('spacewave', false)
    expect(screen.queryByTestId('keep-full-copy')).toBeNull()
  })
})
