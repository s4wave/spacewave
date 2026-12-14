import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { resourceOf } from '@aptre/bldr-sdk/hooks/index.js'
import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import type { Space } from '@s4wave/sdk/space/space.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'
import { SpaceContext } from '@s4wave/web/contexts/resource-contexts.js'

import type { LinkedFolderObservation } from './linked-folder-status.js'
import { linkedFolderNotice } from './linked-folder-status.js'
import {
  DriveLinkedFolderNotice,
  LinkedFolderNoticeView,
} from './LinkedFolderNotice.js'
import type { LinkedFolder } from './useLinkedFolder.js'

const h = vi.hoisted(() => ({
  linked: null as LinkedFolder | null,
  toastError: vi.fn(),
  keepProps: [] as Array<{ providerId: string; linker: boolean }>,
}))

vi.mock('./KeepFullCopy.js', () => ({
  DriveKeepFullCopy: (props: { providerId: string; linker: boolean }) => {
    h.keepProps.push(props)
    return <div data-testid="drive-keep-full-copy" />
  },
}))

vi.mock('./useLinkedFolder.js', () => ({
  useLinkedFolder: () => h.linked,
}))

vi.mock('@s4wave/web/ui/toaster.js', () => ({
  toast: { error: h.toastError },
}))

// observe builds what one session observes of a linked folder.
function observe(
  over: Partial<LinkedFolderObservation> = {},
): LinkedFolderObservation {
  return {
    linker: true,
    online: true,
    node: { kind: 'watching', changing: 0 },
    hold: 'none',
    deviceName: 'Studio Mac',
    cloud: false,
    ...over,
  }
}

// drawn renders the notice one observation draws.
function drawn(over: Partial<LinkedFolderObservation>) {
  const notice = linkedFolderNotice(observe(over))
  if (!notice) throw new Error('no notice')
  return render(<LinkedFolderNoticeView notice={notice} onReset={() => {}} />)
}

// state reads the drawn notice's state.
function state() {
  return screen
    .getByTestId('linked-folder-notice')
    .querySelector('[data-state]')
    ?.getAttribute('data-state')
}

const worldState = {} as Resource<IWorldState>

describe('LinkedFolderNoticeView', () => {
  afterEach(() => {
    cleanup()
  })

  it('shows indexing progress with counts', () => {
    drawn({ node: { kind: 'indexing', files: 42, bytes: 1_200_000 } })
    expect(state()).toBe('linker-indexing')
    expect(screen.getByText('Indexing the folder')).toBeTruthy()
    expect(screen.getByTestId('linked-folder-detail').textContent).toBe(
      '42 files · 1.2 MB',
    )
    expect(screen.getByTestId('linked-folder-notice').dataset.tone).toBe(
      'brand',
    )
  })

  it('shows a watched folder as linked', () => {
    drawn({})
    expect(state()).toBe('linker-watching')
    expect(screen.getByText('Linked')).toBeTruthy()
    expect(screen.queryByTestId('linked-folder-reset')).toBeNull()
  })

  it('offers Reset when the folder root changed', () => {
    drawn({ node: { kind: 'rejected' } })
    expect(state()).toBe('linker-rejected')
    expect(screen.getByRole('alert')).toBeTruthy()
    expect(screen.getByText('The folder is on another disk now')).toBeTruthy()
    expect(screen.getByTestId('linked-folder-reset').textContent).toBe('Reset')
  })

  it('names the storage hold and the spending limit', () => {
    drawn({ hold: 'storage' })
    expect(screen.getByText('Spacewave Cloud storage full')).toBeTruthy()
    cleanup()
    drawn({ hold: 'spending' })
    expect(
      screen.getByText('Spacewave Cloud spending limit reached'),
    ).toBeTruthy()
  })

  it('says a newer version is on its way to a member', () => {
    drawn({ linker: false, node: { kind: 'watching', changing: 3 } })
    expect(state()).toBe('member-newer')
    expect(screen.getByText('A newer version is on its way')).toBeTruthy()
    expect(screen.queryByTestId('linked-folder-holders')).toBeNull()
    expect(screen.queryByTestId('linked-folder-reset')).toBeNull()
  })

  it('names the holders of an unavailable folder', () => {
    drawn({ linker: false, online: false })
    expect(state()).toBe('member-unavailable')
    expect(
      screen.getByText('Unavailable: no holder can serve it now'),
    ).toBeTruthy()
    expect(screen.getByTestId('linked-folder-holders').textContent).toBe(
      'Held by Studio Mac',
    )
    cleanup()
    drawn({ linker: false, online: false, cloud: true })
    expect(screen.getByTestId('linked-folder-holders').textContent).toBe(
      'Held by Studio Mac and Spacewave Cloud',
    )
  })
})

describe('DriveLinkedFolderNotice', () => {
  const resetFolderRoot = vi.fn()

  beforeEach(() => {
    h.linked = {
      folder: '/Users/me/Photos',
      dest: 'photos',
      providerId: 'local',
      observation: observe({ node: { kind: 'rejected' } }),
    }
    h.toastError.mockReset()
    h.keepProps = []
    resetFolderRoot.mockReset()
  })

  afterEach(() => {
    cleanup()
  })

  // renderNotice renders the connected notice in a Space at path.
  function renderNotice(path: string) {
    const space = resourceOf<Space>({
      value: { resetFolderRoot } as unknown as Space,
      loading: false,
      error: null,
      retry: () => {},
    })
    return render(
      <SpaceContext.Provider resource={space}>
        <DriveLinkedFolderNotice
          worldState={worldState}
          driveKey="drive/main"
          currentPath={path}
        />
      </SpaceContext.Provider>,
    )
  }

  it('resets the linked folder root through the Space', async () => {
    resetFolderRoot.mockResolvedValue({})
    renderNotice('/photos')
    await userEvent.click(screen.getByTestId('linked-folder-reset'))
    expect(resetFolderRoot).toHaveBeenCalledWith('/Users/me/Photos')
    await waitFor(() =>
      expect(screen.getByTestId('linked-folder-reset').textContent).toBe(
        'Reset',
      ),
    )
    expect(h.toastError).not.toHaveBeenCalled()
  })

  it('reports a failed reset', async () => {
    resetFolderRoot.mockRejectedValue(new Error('folder missing'))
    renderNotice('/photos')
    await userEvent.click(screen.getByTestId('linked-folder-reset'))
    await waitFor(() => expect(h.toastError).toHaveBeenCalled())
    expect(h.toastError.mock.calls[0][1]).toEqual({
      description: 'folder missing',
    })
  })

  it('hides the notice and the switch away from the linked folder', () => {
    renderNotice('/docs')
    expect(screen.queryByTestId('linked-folder-notice')).toBeNull()
    expect(screen.queryByTestId('drive-keep-full-copy')).toBeNull()
  })

  it('draws the switch below the notice with the session and linker', () => {
    renderNotice('/photos')
    expect(screen.queryByTestId('linked-folder-notice')).not.toBeNull()
    expect(screen.queryByTestId('drive-keep-full-copy')).not.toBeNull()
    expect(h.keepProps.at(-1)).toEqual({ providerId: 'local', linker: true })
  })

  it("draws the switch for a served member's Device with no notice", () => {
    h.linked = {
      folder: '/Users/me/Photos',
      dest: 'photos',
      providerId: 'local',
      observation: observe({ linker: false }),
    }
    renderNotice('/photos')
    expect(screen.queryByTestId('linked-folder-notice')).toBeNull()
    expect(screen.queryByTestId('drive-keep-full-copy')).not.toBeNull()
    expect(h.keepProps.at(-1)).toEqual({ providerId: 'local', linker: false })
  })

  it('draws nothing for an unlinked Drive or a served member', () => {
    h.linked = null
    renderNotice('/')
    expect(screen.queryByTestId('linked-folder-notice')).toBeNull()
    expect(screen.queryByTestId('drive-keep-full-copy')).toBeNull()
    cleanup()
    h.linked = {
      folder: '/Users/me/Photos',
      dest: 'photos',
      providerId: 'local',
      observation: observe({ linker: false }),
    }
    renderNotice('/photos')
    expect(screen.queryByTestId('linked-folder-notice')).toBeNull()
  })
})
