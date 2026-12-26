import { useState } from 'react'
import { render, screen, fireEvent, cleanup } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import {
  SyncActivityDirection,
  SyncP2PState,
  SyncStatusState,
  SyncAccountAccessState,
  SyncUploadHold,
} from '@s4wave/sdk/session/session.pb.js'

import { BottomBarRoot } from '@s4wave/web/frame/bottom-bar-root.js'
import { ViewerFrame } from '@s4wave/web/frame/ViewerFrame.js'
import { SessionRouteContext } from '@s4wave/web/contexts/resource-contexts.js'

import { SyncInspector } from '../system/SyncInspector.js'

import { SessionSyncStatusButton } from './SessionSyncStatusButton.js'
import { type SessionSyncStatusView } from './SessionSyncStatusContext.js'
import { buildSessionSyncStatusView } from './session-sync-status-context.js'

const mockUseSessionSyncStatus = vi.hoisted(() => vi.fn())

vi.mock('./session-sync-status-context.js', async () => {
  const actual = await vi.importActual<
    typeof import('./session-sync-status-context.js')
  >('./session-sync-status-context.js')
  return {
    ...actual,
    useSessionSyncStatus: mockUseSessionSyncStatus,
    useSessionSyncSummary: mockUseSessionSyncStatus,
  }
})

function Harness() {
  const [openMenu, setOpenMenu] = useState('session-sync-status')
  return (
    <BottomBarRoot openMenu={openMenu} setOpenMenu={setOpenMenu}>
      <SessionSyncStatusButton />
      <ViewerFrame />
    </BottomBarRoot>
  )
}

describe('SessionSyncStatusButton', () => {
  afterEach(() => {
    cleanup()
  })

  it.each([
    {
      name: 'connected account with an incomplete local copy',
      view: view({
        access: SyncAccountAccessState.SyncAccountAccessState_LOCAL,
        peer: {
          activePeerCount: 1,
          localCopies: [
            {
              sharedObjectId: 'drive',
              displayName: 'My Drive',
              complete: false,
              bytes: 4096n,
            },
          ],
          transfer: {
            state: SyncStatusState.SyncStatusState_ACTIVE,
            pendingDownloadCount: 1,
          },
        },
      }),
      label: 'Copying Spaces',
      detail:
        '0 of 1 Spaces available offline. You can use your account while copying continues.',
    },
    {
      name: 'copy waiting for a device that holds missing blocks',
      view: view({
        access: SyncAccountAccessState.SyncAccountAccessState_LOCAL,
        peer: {
          activePeerCount: 1,
          localCopies: [
            {
              sharedObjectId: 'drive',
              displayName: 'My Drive',
              complete: true,
            },
            {
              sharedObjectId: 'glados',
              displayName: 'GLaDOS',
              complete: false,
              missingBlocks: 6,
              error: '6 World blocks, first x: block not found',
            },
          ],
          transfer: {},
        },
      }),
      label: 'Waiting for a device',
      detail:
        '1 of 2 Spaces available offline. One Space is waiting for a device that has its latest changes to come online.',
    },
    {
      name: 'durable copy with no peer online',
      view: view({
        access: SyncAccountAccessState.SyncAccountAccessState_LOCAL,
        peer: {
          activePeerCount: 0,
          localCopies: [
            {
              sharedObjectId: 'drive',
              displayName: 'My Drive',
              complete: true,
              bytes: 4096n,
            },
          ],
          transfer: {},
        },
      }),
      label: 'Available offline',
      detail:
        'The latest received Spaces and their contents are stored on this device.',
      spinning: false,
    },
    {
      name: 'local copy out of browser storage',
      view: view({
        access: SyncAccountAccessState.SyncAccountAccessState_LOCAL,
        peer: {
          activePeerCount: 1,
          localCopies: [
            {
              sharedObjectId: 'drive',
              displayName: 'My Drive',
              complete: false,
              error:
                'seg-1: getFileHandle: QuotaExceededError: The operation failed because it would cause the application to exceed its storage quota.',
            },
          ],
          transfer: {},
        },
      }),
      label: 'Storage full',
      detail:
        'This browser is out of storage, so 1 Space cannot be stored on this device. Free up space to continue.',
    },
    {
      name: 'cloud uploads held by full storage',
      view: view({
        access: SyncAccountAccessState.SyncAccountAccessState_READY,
        cloud: {
          transfer: { state: SyncStatusState.SyncStatusState_ACTIVE },
          uploadHold: SyncUploadHold.SyncUploadHold_STORAGE_FULL,
        },
        peer: {},
      }),
      label: 'Spacewave Cloud storage full',
      detail:
        'Uploads from this device wait until your Spacewave Cloud storage has room. Free up space or change your plan to continue.',
    },
    {
      name: 'cloud uploads held by the spending limit',
      view: view({
        access: SyncAccountAccessState.SyncAccountAccessState_READY,
        cloud: {
          transfer: { state: SyncStatusState.SyncStatusState_SYNCED },
          uploadHold: SyncUploadHold.SyncUploadHold_SPENDING_LIMIT,
        },
        peer: {},
      }),
      label: 'Spacewave Cloud spending limit reached',
      detail:
        'Uploads from this device wait until you raise your spending limit. Raise it to continue.',
    },
    ...[
      [
        SyncAccountAccessState.SyncAccountAccessState_PENDING,
        'Account opening',
      ],
      [
        SyncAccountAccessState.SyncAccountAccessState_FAILED,
        'Account unavailable',
      ],
      [
        SyncAccountAccessState.SyncAccountAccessState_UNAUTHENTICATED,
        'Sign in required',
      ],
    ].map(([access, accessLabel]) => ({
      name: String(accessLabel),
      view: view({
        access: access as SyncAccountAccessState,
        cloud: { transfer: { state: SyncStatusState.SyncStatusState_SYNCED } },
        peer: {},
      }),
      label: 'Synced',
      detail: 'All sync work complete.',
      accessLabel: String(accessLabel),
    })),
    {
      name: 'idle cloud',
      view: view({
        access: SyncAccountAccessState.SyncAccountAccessState_READY,
        cloud: { transfer: { state: SyncStatusState.SyncStatusState_SYNCED } },
        peer: {},
      }),
      label: 'Synced',
      detail: 'All sync work complete.',
    },
    {
      name: 'active without visible work',
      view: view({
        access: SyncAccountAccessState.SyncAccountAccessState_READY,
        cloud: { transfer: { state: SyncStatusState.SyncStatusState_ACTIVE } },
        peer: {},
      }),
      label: 'Synced',
      detail: 'All sync work complete.',
      spinning: false,
    },
    {
      name: 'active upload',
      view: view({
        access: SyncAccountAccessState.SyncAccountAccessState_READY,
        cloud: {
          transfer: {
            state: SyncStatusState.SyncStatusState_ACTIVE,
            direction: SyncActivityDirection.SyncActivityDirection_UPLOAD,
            pendingUploadBytes: 4096n,
            uploadBytesPerSecond: 2048n,
            activeUploadBytes: 8192n,
            activeUploadTransferredBytes: 2048n,
            inFlightUploadCount: 1,
          },
        },
        peer: {},
      }),
      label: 'Uploading changes',
      detail: 'Uploading to cloud.',
    },
    {
      name: 'active download',
      view: view({
        access: SyncAccountAccessState.SyncAccountAccessState_READY,
        cloud: {
          transfer: {
            state: SyncStatusState.SyncStatusState_ACTIVE,
            direction: SyncActivityDirection.SyncActivityDirection_DOWNLOAD,
            downloadBytesPerSecond: 4096n,
          },
        },
        peer: {},
      }),
      label: 'Downloading updates',
      detail: 'Downloading from cloud.',
    },
    {
      name: 'local download from peers',
      view: view({
        access: SyncAccountAccessState.SyncAccountAccessState_LOCAL,
        peer: {
          transfer: {
            state: SyncStatusState.SyncStatusState_ACTIVE,
            direction: SyncActivityDirection.SyncActivityDirection_DOWNLOAD,
            downloadBytesPerSecond: 4096n,
          },
        },
      }),
      label: 'Downloading updates',
      detail: 'Downloading from peers.',
    },
    {
      name: 'mixed activity',
      view: view({
        access: SyncAccountAccessState.SyncAccountAccessState_READY,
        cloud: {
          transfer: {
            state: SyncStatusState.SyncStatusState_ACTIVE,
            direction:
              SyncActivityDirection.SyncActivityDirection_UPLOAD_DOWNLOAD,
            uploadBytesPerSecond: 1024n,
            downloadBytesPerSecond: 2048n,
          },
        },
        peer: {},
      }),
      label: 'Syncing changes',
      detail: 'Uploading and downloading.',
    },
    {
      name: 'error',
      view: view({
        access: SyncAccountAccessState.SyncAccountAccessState_READY,
        cloud: {
          transfer: {
            state: SyncStatusState.SyncStatusState_ERROR,
            lastError: 'upload failed',
          },
        },
        peer: {},
      }),
      label: 'Sync needs attention',
      detail: 'upload failed',
    },
    {
      name: 'local ready',
      view: view({
        access: SyncAccountAccessState.SyncAccountAccessState_LOCAL,
        peer: { transfer: { state: SyncStatusState.SyncStatusState_SYNCED } },
      }),
      label: 'Saved on this device',
      detail: 'Changes you make are saved here and work offline.',
    },
    {
      name: 'p2p active',
      view: view({
        access: SyncAccountAccessState.SyncAccountAccessState_READY,
        cloud: { transfer: { state: SyncStatusState.SyncStatusState_SYNCED } },
        peer: { state: SyncP2PState.SyncP2PState_ACTIVE },
      }),
      label: 'Synced',
      detail: 'All sync work complete.',
      p2pLabel: 'P2P active',
    },
    {
      name: 'cloud success with a p2p error',
      view: view({
        access: SyncAccountAccessState.SyncAccountAccessState_READY,
        cloud: { transfer: { state: SyncStatusState.SyncStatusState_SYNCED } },
        peer: {
          state: SyncP2PState.SyncP2PState_ERROR,
          lastError: 'pairing failed',
        },
      }),
      label: 'Synced',
      detail: 'All sync work complete.',
      peerError: 'pairing failed',
      p2pLabel: 'P2P error',
    },
  ])('renders $name status in the collapsed button and popover', (test) => {
    // Project the fixture through the production status context.
    mockUseSessionSyncStatus.mockReturnValue(test.view)

    // Open the status popover inside its bottom bar frame.
    render(<Harness />)

    // Check the cloud or local summary and its independent observations.
    expect(screen.getByTestId('session-sync-status-button')).toBeTruthy()
    expect(
      screen
        .getByTestId('session-sync-status-button')
        .getAttribute('aria-label'),
    ).toBe(`Session sync status: ${test.label}`)
    expect(screen.getAllByText(test.label).length).toBeGreaterThan(0)
    expect(screen.getAllByText(test.detail).length).toBeGreaterThan(0)

    // Check account access separately from the transfer summary.
    if ('accessLabel' in test) {
      expect(screen.getByText(test.accessLabel as string)).toBeTruthy()
    }

    // Keep direct-path failures separate from the cloud result.
    if ('peerError' in test && test.peerError) {
      expect(screen.getByText(test.peerError)).toBeTruthy()
    }
    if ('p2pLabel' in test && test.p2pLabel) {
      expect(screen.getByText(test.p2pLabel)).toBeTruthy()
    }

    // Leave completed transfers still.
    if ('spinning' in test && test.spinning === false) {
      expect(
        screen
          .getByTestId('session-sync-status-button')
          .querySelector('.animate-spin'),
      ).toBeNull()
    }

    // Check that the system inspector presents the same observations.
    cleanup()
    render(
      <div className="bg-background @container p-4">
        <SyncInspector sync={test.view} />
      </div>,
    )
    expect(screen.getAllByText(test.label).length).toBeGreaterThan(0)
    expect(screen.getAllByText(test.detail).length).toBeGreaterThan(0)
    if ('accessLabel' in test) {
      expect(screen.getByText(test.accessLabel as string)).toBeTruthy()
    }
    if ('peerError' in test && test.peerError) {
      expect(screen.getByText(test.peerError)).toBeTruthy()
      expect(screen.queryByText('Cloud error')).toBeNull()
    }
  })

  it('offers Manage billing on the held session only', () => {
    // Render the held session inside its session routes.
    const navigate = vi.fn()
    mockUseSessionSyncStatus.mockReturnValue(
      view({
        access: SyncAccountAccessState.SyncAccountAccessState_READY,
        cloud: {
          transfer: {},
          uploadHold: SyncUploadHold.SyncUploadHold_STORAGE_FULL,
        },
        peer: {},
      }),
    )
    render(
      <SessionRouteContext.Provider value={{ basePath: '/u/1', navigate }}>
        <Harness />
      </SessionRouteContext.Provider>,
    )

    // Manage billing opens the session's billing page.
    expect(
      screen.getAllByText('Spacewave Cloud storage full').length,
    ).toBeGreaterThan(0)
    fireEvent.click(screen.getByTestId('session-sync-manage-billing'))
    expect(navigate).toHaveBeenCalledWith({ path: 'billing' })

    // A session without a hold offers no billing action.
    cleanup()
    mockUseSessionSyncStatus.mockReturnValue(
      view({
        access: SyncAccountAccessState.SyncAccountAccessState_READY,
        cloud: { transfer: {} },
        peer: {},
      }),
    )
    render(
      <SessionRouteContext.Provider value={{ basePath: '/u/1', navigate }}>
        <Harness />
      </SessionRouteContext.Provider>,
    )
    expect(screen.queryByTestId('session-sync-manage-billing')).toBeNull()
  })

  it('offers no Manage billing outside the session routes', () => {
    mockUseSessionSyncStatus.mockReturnValue(
      view({
        access: SyncAccountAccessState.SyncAccountAccessState_READY,
        cloud: {
          transfer: {},
          uploadHold: SyncUploadHold.SyncUploadHold_SPENDING_LIMIT,
        },
        peer: {},
      }),
    )
    render(<Harness />)
    expect(
      screen.getAllByText('Spacewave Cloud spending limit reached').length,
    ).toBeGreaterThan(0)
    expect(screen.queryByTestId('session-sync-manage-billing')).toBeNull()
  })

  it('ignores a cloud hold on a local session', () => {
    const local = view({
      access: SyncAccountAccessState.SyncAccountAccessState_LOCAL,
      cloud: { uploadHold: SyncUploadHold.SyncUploadHold_STORAGE_FULL },
      peer: { transfer: {} },
    })
    expect(local.uploadHold).toBe('none')
    expect(local.summaryLabel).not.toBe('Spacewave Cloud storage full')
  })

  it('closes the popover on Escape', () => {
    mockUseSessionSyncStatus.mockReturnValue(
      view({
        access: SyncAccountAccessState.SyncAccountAccessState_READY,
        cloud: { transfer: { state: SyncStatusState.SyncStatusState_SYNCED } },
        peer: {},
      }),
    )

    render(<Harness />)

    fireEvent.keyDown(screen.getByTestId('session-sync-status-popover'), {
      key: 'Escape',
    })

    expect(screen.queryByTestId('session-sync-status-popover')).toBeNull()
  })

  it('renders compact pack-read diagnostics from the sync snapshot', () => {
    // Provide pack counters through the production projection.
    mockUseSessionSyncStatus.mockReturnValue(
      view({
        access: SyncAccountAccessState.SyncAccountAccessState_READY,
        cloud: {
          transfer: { state: SyncStatusState.SyncStatusState_SYNCED },
          packRangeRequestCount: 3n,
          packRangeResponseBytes: 4096n,
          packIndexTailFetchCount: 1n,
          packIndexTailResponseBytes: 2048n,
          packLastOpenedPacks: 2,
          packLastCandidatePacks: 5,
          packIndexCacheHits: 7n,
          packIndexCacheMisses: 1n,
        },
        peer: {},
      }),
    )

    // Open the status popover inside its bottom bar frame.
    render(<Harness />)

    // Expand diagnostics and check each reported counter.
    fireEvent.click(screen.getByText('Storage diagnostics'))
    expect(screen.getByText('3 / 4.0 KiB')).toBeTruthy()
    expect(screen.getByText('1 / 2.0 KiB')).toBeTruthy()
    expect(screen.getByText('2 opened / 5 candidates')).toBeTruthy()
    expect(screen.getByText('7 hits / 1 misses')).toBeTruthy()
  })

  it('renders in-flight upload progress separately from queued upload bytes', () => {
    // Provide separate queued and in-flight upload totals.
    mockUseSessionSyncStatus.mockReturnValue(
      view({
        access: SyncAccountAccessState.SyncAccountAccessState_READY,
        cloud: {
          transfer: {
            state: SyncStatusState.SyncStatusState_ACTIVE,
            direction: SyncActivityDirection.SyncActivityDirection_UPLOAD,
            pendingUploadBytes: 65536n,
            activeUploadBytes: 32768n,
            activeUploadTransferredBytes: 8192n,
            inFlightUploadCount: 1,
          },
        },
        peer: {},
      }),
    )

    // Open the status popover inside its bottom bar frame.
    render(<Harness />)

    // Check that queued bytes do not replace in-flight progress.
    expect(
      screen.getByText('8.0 KiB / 32 KiB sending · 64 KiB queued'),
    ).toBeTruthy()
  })
})

function view(
  snapshot: Parameters<typeof buildSessionSyncStatusView>[0],
): SessionSyncStatusView {
  return buildSessionSyncStatusView(snapshot, false, null)
}
