import { useState } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { page } from 'vitest/browser'
import { cleanup, render } from 'vitest-browser-react'

import { resourceOf } from '@aptre/bldr-sdk/hooks/index.js'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { Space } from '@s4wave/sdk/space/space.js'
import {
  SyncAccountAccessState,
  SyncUploadHold,
} from '@s4wave/sdk/session/session.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import {
  SessionRouteContext,
  SpaceContext,
} from '@s4wave/web/contexts/resource-contexts.js'
import { BottomBarRoot } from '@s4wave/web/frame/bottom-bar-root.js'
import { ViewerFrame } from '@s4wave/web/frame/ViewerFrame.js'
import { SessionSyncStatusButton } from '@s4wave/app/session/SessionSyncStatusButton.js'
import { buildSessionSyncStatusView } from '@s4wave/app/session/session-sync-status-context.js'

import type { LinkedFolderObservation } from './linked-folder-status.js'
import { DriveLinkedFolderNotice } from './LinkedFolderNotice.js'
import type { LinkedFolder } from './useLinkedFolder.js'

const h = vi.hoisted(() => ({
  linked: null as LinkedFolder | null,
  sync: null as unknown,
}))

vi.mock('./useLinkedFolder.js', () => ({
  useLinkedFolder: () => h.linked,
}))

vi.mock('./KeepFullCopy.js', () => ({
  DriveKeepFullCopy: () => null,
}))

vi.mock('@s4wave/app/session/session-sync-status-context.js', async () => {
  const actual = await vi.importActual<
    typeof import('@s4wave/app/session/session-sync-status-context.js')
  >('@s4wave/app/session/session-sync-status-context.js')
  return {
    ...actual,
    useSessionSyncStatus: () => h.sync,
    useSessionSyncSummary: () => h.sync,
  }
})

const worldState = {} as Resource<IWorldState>

const space = resourceOf<Space>({
  value: { resetFolderRoot: async () => ({}) } as unknown as Space,
  loading: false,
  error: null,
  retry: () => {},
})

// observe builds what one session observes of a linked folder.
function observe(
  over: Partial<LinkedFolderObservation> = {},
): LinkedFolderObservation {
  return {
    linker: true,
    online: true,
    node: { kind: 'watching', changing: 0 },
    hold: 'none',
    deviceName: 'Studio MacBook Pro (Living Room)',
    cloud: false,
    ...over,
  }
}

// DriveColumn stands a linked folder's notice above a Drive listing.
function DriveColumn() {
  return (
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
  )
}

// expectNoOverflow checks that nothing in the page scrolls sideways.
function expectNoOverflow() {
  const root = document.documentElement
  expect(root.scrollWidth).toBeLessThanOrEqual(root.clientWidth)
  for (const el of document.querySelectorAll<HTMLElement>(
    '[data-testid="drive-column"], [data-testid="linked-folder-notice"]',
  )) {
    expect(el.scrollWidth).toBeLessThanOrEqual(el.clientWidth)
  }
}

async function capture(name: string) {
  return page.screenshot({
    path: `__screenshots__/linked-folder/${name}.png`,
  })
}

const states: Array<{
  name: string
  observation: LinkedFolderObservation
  text: string
}> = [
  {
    name: 'indexing',
    observation: observe({
      node: { kind: 'indexing', files: 128_406, bytes: 48_213_000_000 },
    }),
    text: 'Indexing the folder',
  },
  {
    name: 'watching',
    observation: observe({ node: { kind: 'watching', changing: 3 } }),
    text: 'Linked',
  },
  {
    name: 'root-changed',
    observation: observe({ node: { kind: 'rejected' } }),
    text: 'The folder is on another disk now',
  },
  {
    name: 'storage-full',
    observation: observe({ hold: 'storage' }),
    text: 'Spacewave Cloud storage full',
  },
  {
    name: 'member-newer',
    observation: observe({
      linker: false,
      node: { kind: 'watching', changing: 1 },
    }),
    text: 'A newer version is on its way',
  },
  {
    name: 'member-unavailable',
    observation: observe({ linker: false, online: false }),
    text: 'Unavailable: no holder can serve it now',
  },
  {
    name: 'member-available',
    observation: observe({ linker: false, online: false, cloud: true }),
    text: 'Available from its holders',
  },
]

describe('linked folder notice at 360px', () => {
  it.each(states)('draws $name without sideways scroll', async (state) => {
    await page.viewport(360, 720)
    h.linked = {
      folder: '/Users/me/Pictures/Photos Library',
      dest: 'photos',
      providerId: 'spacewave',
      observation: state.observation,
    }
    await render(<DriveColumn />)

    await expect.element(page.getByText(state.text)).toBeInTheDocument()
    expectNoOverflow()
    await capture(state.name)
    await cleanup()
  })

  it('offers Manage billing in the held sync popover', async () => {
    await page.viewport(360, 720)
    h.sync = buildSessionSyncStatusView(
      {
        access: SyncAccountAccessState.SyncAccountAccessState_READY,
        cloud: {
          transfer: {},
          uploadHold: SyncUploadHold.SyncUploadHold_SPENDING_LIMIT,
        },
        peer: {},
      },
      false,
      null,
    )
    const navigate = vi.fn()
    function Popover() {
      const [openMenu, setOpenMenu] = useState('session-sync-status')
      return (
        <SessionRouteContext.Provider value={{ basePath: '/u/1', navigate }}>
          <div className="bg-background h-180 w-full">
            <BottomBarRoot openMenu={openMenu} setOpenMenu={setOpenMenu}>
              <SessionSyncStatusButton />
              <ViewerFrame />
            </BottomBarRoot>
          </div>
        </SessionRouteContext.Provider>
      )
    }
    await render(<Popover />)

    await expect
      .element(page.getByTestId('session-sync-manage-billing'))
      .toBeInTheDocument()
    expect(document.documentElement.scrollWidth).toBeLessThanOrEqual(
      document.documentElement.clientWidth,
    )
    await capture('sync-spending-limit')
    await page.getByTestId('session-sync-manage-billing').click()
    expect(navigate).toHaveBeenCalledWith({ path: 'billing' })
    await cleanup()
  })
})
