import { describe, expect, it, vi } from 'vitest'
import { page } from 'vitest/browser'
import { cleanup, render } from 'vitest-browser-react'

import { resourceOf } from '@aptre/bldr-sdk/hooks/index.js'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { Space } from '@s4wave/sdk/space/space.js'
import type { Session } from '@s4wave/sdk/session/session.js'
import type { WatchKeepLinkedCopiesResponse } from '@s4wave/sdk/session/session.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import {
  SessionContext,
  SpaceContext,
} from '@s4wave/web/contexts/resource-contexts.js'

import type { LinkedFolderObservation } from './linked-folder-status.js'
import { DriveLinkedFolderNotice } from './LinkedFolderNotice.js'
import type { LinkedFolder } from './useLinkedFolder.js'

const h = vi.hoisted(() => ({
  linked: null as LinkedFolder | null,
}))

vi.mock('./useLinkedFolder.js', () => ({
  useLinkedFolder: () => h.linked,
}))

vi.mock('@s4wave/app/system/useSystemStatus.js', () => ({
  useWatchSpacesList: () => [
    {
      entry: {
        source: 'created',
        ref: { providerResourceRef: { id: 'space-1' } },
      },
    },
  ],
}))

vi.mock('@s4wave/web/contexts/space-container-context.js', () => ({
  SpaceContainerContext: { useContextSafe: () => ({ spaceId: 'space-1' }) },
}))

vi.mock('@s4wave/app/session/session-sync-status-context.js', async () => {
  const actual = await vi.importActual<
    typeof import('@s4wave/app/session/session-sync-status-context.js')
  >('@s4wave/app/session/session-sync-status-context.js')
  return {
    ...actual,
    useSessionSyncStatus: () => null,
    useSessionSyncSummary: () => null,
  }
})

const worldState = {} as Resource<IWorldState>

const space = resourceOf<Space>({
  value: { resetFolderRoot: async () => ({}) } as unknown as Space,
  loading: false,
  error: null,
  retry: () => {},
})

// Save is one write the test settles by hand.
interface Save {
  keep: boolean
  resolve: (revision: number) => void
  reject: (err: Error) => void
}

// FakeSession stands in for a local session: its watch yields what the test
// pushes, and each save waits for the test to settle it.
class FakeSession {
  private queue: WatchKeepLinkedCopiesResponse[] = []
  private wake: (() => void) | null = null
  saves: Save[] = []

  // push sends a stored value at a revision, as the Go watch does.
  push(keep: boolean, revision: number) {
    this.queue.push({ keep, revision: BigInt(revision) })
    this.wake?.()
  }

  watchKeepLinkedCopies(signal?: AbortSignal) {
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
    return new Promise<{ revision: bigint }>((resolve, reject) => {
      this.saves.push({
        keep,
        resolve: (revision) => resolve({ revision: BigInt(revision) }),
        reject,
      })
    })
  }
}

// member is what a member Device observes of a linked folder it does not
// link and cannot reach now.
const member: LinkedFolderObservation = {
  linker: false,
  online: false,
  node: { kind: 'watching', changing: 0 },
  hold: 'none',
  deviceName: 'Studio MacBook Pro (Living Room)',
  cloud: true,
}

// DriveColumn stands the linked folder's notice and this Device's switch
// above a Drive listing.
function DriveColumn({ fake }: { fake: FakeSession }) {
  const session = resourceOf({
    value: fake as unknown as Session,
    loading: false,
    error: null,
    retry: () => {},
  })
  return (
    <SessionContext.Provider resource={session}>
      <SpaceContext.Provider resource={space}>
        <div
          data-testid="drive-column"
          className="bg-background text-foreground flex h-160 w-full flex-col overflow-hidden"
        >
          <DriveLinkedFolderNotice
            worldState={worldState}
            driveKey="drive/main"
            currentPath="/photos"
          />
          <ul className="flex-1 p-2 text-xs">
            <li>IMG_2041.heic</li>
            <li>IMG_2042.heic</li>
          </ul>
        </div>
      </SpaceContext.Provider>
    </SessionContext.Provider>
  )
}

// expectNoOverflow checks that nothing in the page scrolls sideways.
function expectNoOverflow() {
  const root = document.documentElement
  expect(root.scrollWidth).toBeLessThanOrEqual(root.clientWidth)
  for (const el of document.querySelectorAll<HTMLElement>(
    '[data-testid="drive-column"], [data-testid="linked-folder-notice"], [data-testid="keep-full-copy"]',
  )) {
    expect(el.scrollWidth).toBeLessThanOrEqual(el.clientWidth)
  }
}

// expectDrawn waits for the switch to draw a state and checks its width.
async function expectDrawn(state: string, hint: string, checked: boolean) {
  await expect
    .element(page.getByTestId('keep-full-copy-hint'))
    .toHaveTextContent(hint)
  const row = document.querySelector('[data-testid="keep-full-copy"]')
  expect(row?.querySelector('[data-state]')?.getAttribute('data-state')).toBe(
    state,
  )
  expect(
    page.getByRole('switch', { name: 'Keep a full copy' }).element(),
  ).toHaveAttribute('aria-checked', String(checked))
  expectNoOverflow()
  await Promise.all(document.getAnimations().map((a) => a.finished))
  await page.screenshot({ path: `__screenshots__/keep-full-copy/${state}.png` })
}

describe('keep a full copy switch at 360px', () => {
  it('turns on and off, and retries a failed save', async () => {
    await page.viewport(360, 720)
    h.linked = {
      folder: '/Users/me/Pictures/Photos Library',
      dest: 'photos',
      providerId: 'local',
      observation: member,
    }
    const fake = new FakeSession()
    await render(<DriveColumn fake={fake} />)

    // The switch waits for the stored setting.
    await expectDrawn('loading', 'Checking this Device', false)
    await expect
      .element(page.getByRole('switch', { name: 'Keep a full copy' }))
      .toBeDisabled()

    // The stored setting is off.
    fake.push(false, 1)
    await expectDrawn('off', 'This Device fetches files when opened', false)

    // Turning on offers no press until the save lands.
    await page.getByRole('switch', { name: 'Keep a full copy' }).click()
    await expectDrawn('turning-on', 'Turning on', true)
    await expect
      .element(page.getByRole('switch', { name: 'Keep a full copy' }))
      .toBeDisabled()
    fake.saves[0].resolve(2)
    await expectDrawn('on', 'This Device keeps a full copy', true)
    fake.push(true, 2)

    // A failed save keeps the stored value and offers Retry.
    await page.getByRole('switch', { name: 'Keep a full copy' }).click()
    await expectDrawn('turning-off', 'Turning off', false)
    fake.saves[1].reject(new Error('disk busy'))
    await expectDrawn('failed', 'Could not save the setting', true)
    await expect
      .element(page.getByTestId('keep-full-copy-retry'))
      .toBeInTheDocument()

    // Retry saves the value the failed press asked for.
    await page.getByTestId('keep-full-copy-retry').click()
    await expectDrawn('turning-off', 'Turning off', false)
    expect(fake.saves[2].keep).toBe(false)
    fake.saves[2].resolve(3)
    await expectDrawn('off', 'This Device fetches files when opened', false)
    expect(
      document.querySelector('[data-testid="keep-full-copy-retry"]'),
    ).toBeNull()
    await cleanup()
  })
})
