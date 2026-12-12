import { useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { page } from 'vitest/browser'
import { cleanup, render } from 'vitest-browser-react'

import {
  SyncAccountAccessState,
  SyncActivityDirection,
  SyncP2PState,
  SyncStatusState,
  SyncTransportState,
} from '@s4wave/sdk/session/session.pb.js'
import { SystemStatusButton } from '@s4wave/app/system/SystemStatusButton.js'
import { BottomBarRoot } from '@s4wave/web/frame/bottom-bar-root.js'
import { ViewerFrame } from '@s4wave/web/frame/ViewerFrame.js'

import { SessionBackgroundPluginsButton } from './SessionBackgroundPluginsButton.js'
import { SessionSyncStatusButton } from './SessionSyncStatusButton.js'
import { type SessionSyncStatusView } from './SessionSyncStatusContext.js'
import { buildSessionSyncStatusView } from './session-sync-status-context.js'

const mockUseSessionSyncStatus = vi.hoisted(() => vi.fn())

vi.mock('./SessionSyncStatusContext.js', async () => {
  const actual = await vi.importActual<
    typeof import('./SessionSyncStatusContext.js')
  >('./SessionSyncStatusContext.js')
  return {
    ...actual,
    useSessionSyncStatus: mockUseSessionSyncStatus,
    useSessionSyncSummary: mockUseSessionSyncStatus,
  }
})
vi.mock('./useBackgroundPlugins.js', () => ({
  useBackgroundPlugins: () => ({
    entries: [{ spaceId: 'space-1', pluginId: 'glados-matrix' }],
    set: vi.fn(),
  }),
}))
vi.mock('@s4wave/app/system/useSystemStatus.js', () => ({
  useWatchSpacesList: () => [],
}))
vi.mock('@s4wave/app/system/SystemStatusDashboard.js', () => ({
  SystemStatusDashboard: () => null,
}))

// view projects a snapshot through the production status projection.
function view(
  snapshot: Parameters<typeof buildSessionSyncStatusView>[0],
): SessionSyncStatusView {
  return buildSessionSyncStatusView(snapshot, false, null)
}

const peerId = (n: number) => `12D3KooWEq4a5Stqovn91VSJtbeHE9uJQKC52eV7bXam${n}`

// states holds one fixture per sync state the popover renders. The local
// fixture mirrors a real account with five Spaces and three linked Sessions.
const states: { name: string; view: SessionSyncStatusView }[] = [
  {
    name: 'local-offline',
    view: view({
      access: SyncAccountAccessState.SyncAccountAccessState_LOCAL,
      peer: {
        activePeerCount: 3,
        networkState: SyncTransportState.SyncTransportState_ONLINE,
        peerUploadBytes: 225280n,
        transfer: {
          state: SyncStatusState.SyncStatusState_SYNCED,
          lastActivityAt: new Date(2026, 11, 10, 17, 11),
        },
        localCopies: [
          ['Developer', 4608n, 24n],
          ['aperture', 1024n, 2n],
          ['calmes', 0n, 0n],
          ['experimentation', 0n, 0n],
          ['glados-walk', 6246n, 1n],
        ].map(([displayName, bytes, blocks], i) => ({
          sharedObjectId: `so-${i}`,
          displayName: displayName as string,
          complete: true,
          bytes: bytes as bigint,
          blocks: blocks as bigint,
        })),
        peers: [1, 2, 3].map((n) => ({
          peerId: peerId(n),
          connected: n !== 3,
          uploadedBytes: 75000n * BigInt(n),
        })),
      },
    }),
  },
  {
    name: 'local-copying',
    view: view({
      access: SyncAccountAccessState.SyncAccountAccessState_LOCAL,
      peer: {
        activePeerCount: 1,
        networkState: SyncTransportState.SyncTransportState_ONLINE,
        transfer: {
          state: SyncStatusState.SyncStatusState_ACTIVE,
          direction: SyncActivityDirection.SyncActivityDirection_DOWNLOAD,
          downloadBytesPerSecond: 1_500_000n,
        },
        localCopies: [
          {
            sharedObjectId: 'a',
            displayName: 'My Drive',
            complete: true,
            bytes: 1_048_576n,
            blocks: 120n,
          },
          {
            sharedObjectId: 'b',
            displayName: 'Photos from the 2026 company offsite in Lisbon',
            complete: false,
            bytes: 52_428_800n,
            blocks: 900n,
          },
        ],
      },
    }),
  },
  {
    name: 'local-storage-full',
    view: view({
      access: SyncAccountAccessState.SyncAccountAccessState_LOCAL,
      peer: {
        activePeerCount: 1,
        networkState: SyncTransportState.SyncTransportState_ONLINE,
        localCopies: [
          {
            sharedObjectId: 'a',
            displayName: 'Archive',
            complete: false,
            bytes: 8_388_608n,
            blocks: 300n,
            error: 'QuotaExceededError: storage quota exceeded',
          },
        ],
      },
    }),
  },
  {
    name: 'cloud-uploading',
    view: view({
      access: SyncAccountAccessState.SyncAccountAccessState_READY,
      cloud: {
        transfer: {
          state: SyncStatusState.SyncStatusState_ACTIVE,
          direction: SyncActivityDirection.SyncActivityDirection_UPLOAD,
          uploadBytesPerSecond: 320_000n,
          pendingUploadBytes: 65536n,
          activeUploadBytes: 32768n,
          activeUploadTransferredBytes: 8192n,
          inFlightUploadCount: 1,
        },
      },
      peer: { state: SyncP2PState.SyncP2PState_IDLE },
    }),
  },
  {
    name: 'cloud-error',
    view: view({
      access: SyncAccountAccessState.SyncAccountAccessState_READY,
      cloud: {
        transfer: {
          state: SyncStatusState.SyncStatusState_ERROR,
          lastError: 'upload failed: connection reset by peer',
        },
      },
      peer: {},
    }),
  },
]

function Harness({ open }: { open: string }) {
  const [openMenu, setOpenMenu] = useState(open)
  return (
    <div className="bg-background text-foreground fixed inset-0 flex flex-col">
      <BottomBarRoot openMenu={openMenu} setOpenMenu={setOpenMenu}>
        <SessionBackgroundPluginsButton />
        <SystemStatusButton />
        <SessionSyncStatusButton />
        <ViewerFrame>
          <div className="flex-1" />
        </ViewerFrame>
      </BottomBarRoot>
    </div>
  )
}

function browserName(): string {
  return navigator.userAgent.includes('Chrome') ? 'chromium' : 'webkit'
}

async function capture(name: string) {
  await page.screenshot({
    path: `__screenshots__/session-sync-status/${browserName()}-${name}.png`,
  })
}

describe('SessionSyncStatusButton surface', () => {
  afterEach(() => {
    void cleanup()
  })

  it.each(states)(
    'renders the $name popover inside the viewport',
    async (s) => {
      mockUseSessionSyncStatus.mockReturnValue(s.view)
      await page.viewport(1280, 800)
      await render(<Harness open="session-sync-status" />)
      const popover = document.querySelector<HTMLElement>(
        '[data-testid="session-sync-status-popover"]',
      )
      expect(popover).not.toBeNull()
      // The popover fits the viewport and nothing in it scrolls sideways.
      const rect = popover!.getBoundingClientRect()
      expect(rect.top).toBeGreaterThanOrEqual(0)
      expect(rect.right).toBeLessThanOrEqual(window.innerWidth)
      expect(popover!.scrollWidth).toBeLessThanOrEqual(popover!.clientWidth)
      await capture(s.name)
    },
  )

  it('gives each bottom-bar status item its own icon', async () => {
    mockUseSessionSyncStatus.mockReturnValue(states[0].view)
    await render(<Harness open="" />)
    // Compare the drawn shapes alone, so a recolor or an attribute cannot
    // hide a duplicate glyph.
    const shapes = [
      '[data-testid="session-background-plugins-button"] svg',
      '[data-testid="session-sync-status-button"] svg',
      '[aria-label="Open system status view"] svg',
    ].map((selector) => {
      const svg = document.querySelector(selector)
      expect(svg, selector).not.toBeNull()
      return [...svg!.querySelectorAll('path, circle, rect, line, polyline')]
        .map((shape) => shape.outerHTML)
        .join('')
    })
    expect(new Set(shapes).size).toBe(shapes.length)
    await capture('bar')
  })
})
