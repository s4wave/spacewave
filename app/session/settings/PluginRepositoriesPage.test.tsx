import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { State } from '@go/github.com/s4wave/spacewave/forge/task/task.pb.js'

import type { PluginRepositoryInventory } from './plugin-repositories.js'

// Watched is the state of one mocked session watch.
interface Watched {
  value: object | null
  last: object | null
  loading: boolean
  error: Error | null
  retry: () => void
}

const mocks = vi.hoisted(() => ({
  navigateSession: vi.fn(),
  // session is the mounted Session. Its watches return their mocked state,
  // which the mocked useStreamingResource passes through.
  session: {
    ensureDeveloperSpace: vi.fn(),
    watchDeveloperSpace: (): unknown => mocks.recorded,
    watchResourcesList: (): unknown => mocks.spaces,
  },
  recorded: undefined as Watched | undefined,
  spaces: undefined as Watched | undefined,
  spaceValue: true,
  space: {
    fetchPluginRepository: vi.fn(),
    validatePluginRepository: vi.fn(),
    updatePluginRepository: vi.fn(),
    buildSpacePlugin: vi.fn(),
  },
  inventory: undefined as PluginRepositoryInventory | undefined,
  watched: undefined as
    | {
        task: { taskState?: number; result?: { success?: boolean } }
        last: boolean
      }
    | undefined,
}))

vi.mock('@aptre/bldr-sdk/hooks/useResource.js', () => ({
  useResource: () => ({
    value: mocks.spaceValue
      ? { space: mocks.space, sharedObjectId: 'developer' }
      : null,
    loading: false,
    error: null,
  }),
}))

vi.mock('@aptre/bldr-sdk/hooks/useStreamingResource.js', () => ({
  useStreamingResource: (
    parent: { value: unknown },
    watch: (parent: unknown) => unknown,
  ) =>
    parent.value === mocks.session
      ? watch(parent.value)
      : { value: mocks.watched, loading: false, error: null },
}))

vi.mock('@s4wave/web/hooks/useWorldQuery.js', () => ({
  useWorldQuery: () => ({
    value: mocks.inventory,
    loading: false,
    error: null,
  }),
}))

vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  SessionContext: {
    useContext: () => ({ value: mocks.session }),
  },
  useSessionNavigate: () => mocks.navigateSession,
}))

vi.mock('@s4wave/web/router/router-context.js', () => ({
  useNavigate: () => vi.fn(),
}))

import { PluginRepositoriesPage } from './PluginRepositoriesPage.js'

const laptop = { key: 'devices/laptop', label: 'Laptop', buildCapable: true }

const pinned = 'aaaaaaa1111111111111111111111111111111111'
const newer = 'bbbbbbb2222222222222222222222222222222222'

// loadingWatch is a watch that has not answered yet.
const loadingWatch: Watched = {
  value: null,
  last: null,
  loading: true,
  error: null,
  retry: () => {},
}

// loaded is a watch that reported value.
function loaded(value: object): Watched {
  return { ...loadingWatch, value, loading: false }
}

// failedWatch is a watch that failed, keeping last.
function failedWatch(last: object | null, retry: () => void): Watched {
  const error = new Error('stream closed')
  return { value: null, last, loading: false, error, retry }
}

// spacesNamed lists a Space for each id and name.
function spacesNamed(...spaces: [id: string, name: string][]): Watched {
  return loaded({
    spacesList: spaces.map(([id, name]) => ({
      entry: { ref: { providerResourceRef: { id } } },
      spaceMeta: { name },
    })),
  })
}

describe('PluginRepositoriesPage', () => {
  beforeEach(() => {
    for (const mock of Object.values(mocks.space)) mock.mockReset()
    mocks.session.ensureDeveloperSpace.mockReset()
    mocks.session.ensureDeveloperSpace.mockResolvedValue({
      sharedObjectId: 'developer',
    })
    mocks.recorded = loaded({ developerSpaceId: 'developer' })
    mocks.spaces = spacesNamed(['developer', 'Renamed by its owner'])
    mocks.spaceValue = true
    mocks.space.fetchPluginRepository.mockResolvedValue({
      taskKey: 'fetch/task',
    })
    mocks.space.buildSpacePlugin.mockResolvedValue({ taskKey: 'build/task' })
    mocks.inventory = {
      devices: [laptop],
      addDeviceWizards: [],
      repositories: [],
    }
    mocks.watched = undefined
  })
  afterEach(cleanup)

  it('offers to add a Device when the Space has none', () => {
    // Render a Space without Devices but with an open Add Device wizard.
    mocks.inventory = {
      devices: [],
      addDeviceWizards: ['wizard/add-device-1'],
      repositories: [],
    }
    render(<PluginRepositoriesPage />)

    // The page explains the missing Device and hides the form it can't use.
    expect(screen.getByText(/A Device downloads and builds/)).toBeDefined()
    expect(screen.queryByPlaceholderText('owner/repo or GitHub URL')).toBe(null)

    // Adding a Device reopens the Space's wizard.
    fireEvent.click(screen.getByRole('button', { name: 'Add a Device' }))
    expect(mocks.navigateSession).toHaveBeenCalledWith({
      path: 'so/developer/-/wizard/add-device-1',
    })
  })

  it('asks for a Device that can build when none can', () => {
    // Render a Space whose only Device has no Worker.
    mocks.inventory = {
      devices: [{ ...laptop, buildCapable: false }],
      addDeviceWizards: [],
      repositories: [],
    }
    render(<PluginRepositoriesPage />)

    expect(screen.getByText(/can build right now/)).toBeDefined()
    expect(screen.getByRole('button', { name: 'Add a Device' })).toBeDefined()
  })

  it('queues the fetch on the Device and reports its Task', async () => {
    // Submit a repository with surrounding spaces.
    const { rerender } = render(<PluginRepositoriesPage />)
    fireEvent.change(screen.getByPlaceholderText('owner/repo or GitHub URL'), {
      target: { value: ' s4wave/spreadsheet ' },
    })
    fireEvent.click(screen.getByRole('button', { name: 'Add' }))

    // The fetch runs on the only Device and shows progress.
    expect(
      await screen.findByText('Downloading s4wave/spreadsheet on Laptop…'),
    ).toBeDefined()
    expect(mocks.space.fetchPluginRepository).toHaveBeenCalledWith({
      repository: 's4wave/spreadsheet',
      deviceKey: 'devices/laptop',
    })

    // The completed Task replaces the progress line.
    mocks.watched = {
      task: { taskState: State.TaskState_COMPLETE, result: { success: true } },
      last: true,
    }
    rerender(<PluginRepositoriesPage />)
    expect(
      screen.getByText(
        'Added s4wave/spreadsheet. Review it below to build its plugins.',
      ),
    ).toBeDefined()
  })

  it('shows a fetched commit newer than the pinned one', () => {
    // Render one current and one stale repository.
    mocks.inventory = {
      devices: [laptop],
      addDeviceWizards: [],
      repositories: [
        { name: 's4wave/current', pinnedCommit: pinned, fetchedCommit: pinned },
        { name: 's4wave/stale', pinnedCommit: pinned, fetchedCommit: newer },
      ],
    }
    render(<PluginRepositoriesPage />)

    // Only the stale repository offers its newer commit. Checking it refetches.
    expect(screen.getByText('Up to date · aaaaaaa')).toBeDefined()
    expect(
      screen.getByTitle('Pinned at aaaaaaa. GitHub has bbbbbbb.'),
    ).toBeDefined()
    fireEvent.click(
      screen.getAllByRole('button', { name: 'Check for updates' })[1],
    )
    expect(mocks.space.fetchPluginRepository).toHaveBeenCalledWith({
      repository: 's4wave/stale',
      deviceKey: 'devices/laptop',
    })
  })

  it('updates to the fetched commit and reviews it', async () => {
    // Render one current and one stale repository.
    mocks.inventory = {
      devices: [laptop],
      addDeviceWizards: [],
      repositories: [
        { name: 's4wave/current', pinnedCommit: pinned, fetchedCommit: pinned },
        { name: 's4wave/stale', pinnedCommit: pinned, fetchedCommit: newer },
      ],
    }
    mocks.space.updatePluginRepository.mockResolvedValue({ commit: newer })
    mocks.space.validatePluginRepository.mockResolvedValue({
      commit: newer,
      sourceKey: 'plugin-repos/s4wave/stale/workdir',
      validation: { plugins: [{ manifestId: 'stale' }] },
    })
    render(<PluginRepositoriesPage />)

    // Only the stale repository offers Update. It checks out the fetched
    // commit, then opens that commit's review.
    const update = screen.getAllByRole('button', { name: 'Update' })
    expect(update).toHaveLength(1)
    fireEvent.click(update[0])
    expect(await screen.findByText('Review s4wave/stale')).toBeDefined()
    expect(mocks.space.updatePluginRepository).toHaveBeenCalledWith({
      repository: 's4wave/stale',
      commit: newer,
    })
    expect(mocks.space.validatePluginRepository).toHaveBeenCalledWith({
      repository: 's4wave/stale',
    })

    // The listing still shows the replaced commit until its next read, which
    // does not mark the review stale.
    expect(screen.queryByText(/moved to another commit/)).toBe(null)
  })

  it('reports a refused update with its next step', async () => {
    // Render a stale repository whose fetched commit moved since the read.
    mocks.inventory = {
      devices: [laptop],
      addDeviceWizards: [],
      repositories: [
        { name: 's4wave/stale', pinnedCommit: pinned, fetchedCommit: newer },
      ],
    }
    mocks.space.updatePluginRepository.mockRejectedValue(
      new Error('the newest fetched commit is ccc; check for updates again'),
    )
    render(<PluginRepositoriesPage />)

    fireEvent.click(screen.getByRole('button', { name: 'Update' }))
    expect(
      await screen.findByText(
        'Could not update s4wave/stale: the newest fetched commit is ccc; check for updates again',
      ),
    ).toBeDefined()
    expect(mocks.space.validatePluginRepository).not.toHaveBeenCalled()
  })

  it('reviews the pinned commit and builds it on confirm', async () => {
    // Render one repository whose pinned commit validates.
    mocks.inventory = {
      devices: [laptop],
      addDeviceWizards: [],
      repositories: [
        { name: 's4wave/colors', pinnedCommit: pinned, fetchedCommit: pinned },
      ],
    }
    mocks.space.validatePluginRepository.mockResolvedValue({
      commit: pinned,
      sourceKey: 'plugin-repos/s4wave/colors/workdir',
      validation: { plugins: [{ manifestId: 'colors' }] },
    })
    render(<PluginRepositoriesPage />)

    // Reviewing validates the repository and opens the sheet.
    fireEvent.click(screen.getByRole('button', { name: 'Review' }))
    expect(await screen.findByText('Review s4wave/colors')).toBeDefined()
    expect(mocks.space.validatePluginRepository).toHaveBeenCalledWith({
      repository: 's4wave/colors',
    })

    // Confirming builds the reviewed commit on the Device.
    fireEvent.click(screen.getByRole('button', { name: 'Build' }))
    expect(
      await screen.findByText('Building s4wave/colors on Laptop…'),
    ).toBeDefined()
    expect(mocks.space.buildSpacePlugin).toHaveBeenCalledWith({
      sourceKey: 'plugin-repos/s4wave/colors/workdir',
      commit: pinned,
      manifestId: 'colors',
      deviceKey: 'devices/laptop',
      milliCpu: 1000n,
      memoryBytes: 2n << 30n,
    })
  })

  it('does not create a Developer Space on mount and creates only on explicit click', () => {
    mocks.recorded = loaded({})
    mocks.spaces = loaded({})
    mocks.spaceValue = false
    mocks.inventory = undefined
    render(<PluginRepositoriesPage />)

    expect(mocks.session.ensureDeveloperSpace).not.toHaveBeenCalled()
    const btn = screen.getByRole('button', { name: 'Create Developer Space' })
    fireEvent.click(btn)
    expect(mocks.session.ensureDeveloperSpace).toHaveBeenCalledTimes(1)
  })

  it('ignores a Space that is only named Developer', () => {
    mocks.recorded = loaded({})
    mocks.spaces = spacesNamed(['someone-elses', 'Developer'])
    render(<PluginRepositoriesPage />)
    expect(
      screen.getByRole('button', { name: 'Create Developer Space' }),
    ).toBeDefined()
  })

  it('offers setup again when the recorded Space is gone', () => {
    mocks.spaces = spacesNamed(['another', 'Notes'])
    render(<PluginRepositoriesPage />)
    expect(
      screen.getByRole('button', { name: 'Create Developer Space' }),
    ).toBeDefined()
  })

  it.each(['recorded', 'spaces'] as const)(
    'does not offer setup while the %s watch loads',
    (watch) => {
      mocks.recorded = loaded({})
      mocks.spaces = loaded({})
      mocks[watch] = loadingWatch
      mocks.spaceValue = false
      mocks.inventory = undefined
      render(<PluginRepositoriesPage />)

      expect(screen.getByText('Opening your Developer Space…')).toBeDefined()
      expect(
        screen.queryByRole('button', { name: 'Create Developer Space' }),
      ).toBe(null)
    },
  )

  it.each(['recorded', 'spaces'] as const)(
    'offers a retry instead of setup when the %s watch fails',
    (watch) => {
      const retry = vi.fn()
      mocks.recorded = loaded({})
      mocks.spaces = loaded({})
      mocks[watch] = failedWatch({}, retry)
      mocks.spaceValue = false
      mocks.inventory = undefined
      render(<PluginRepositoriesPage />)

      expect(screen.getByRole('alert').textContent).toContain('stream closed')
      expect(
        screen.queryByRole('button', { name: 'Create Developer Space' }),
      ).toBe(null)
      fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
      expect(retry).toHaveBeenCalledTimes(1)
    },
  )
})
