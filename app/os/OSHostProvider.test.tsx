import { use } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'

import type { Resource } from '@aptre/bldr-sdk/hooks/useResource.js'
import {
  DeviceAvailabilityState,
  DeviceCapabilityState,
  DeviceSetupState,
  type DeviceAvailability,
} from '@s4wave/sdk/device/device.pb.js'
import type { IWorldState } from '@s4wave/sdk/world/world-state.js'

// The fixture Space: its Device keys, each one's availability, this
// client's Space and session peer. Tests change them and call push().
const h = vi.hoisted(() => ({
  keys: [] as string[],
  listError: null as Error | null,
  listRetry: vi.fn(),
  avail: {} as Record<string, unknown>,
  watchers: new Set<() => void>(),
  space: null as unknown,
}))

vi.mock('@s4wave/web/contexts/space-container-context.js', () => ({
  SpaceContainerContext: { useContext: () => ({ spaceId: 'test-space' }) },
}))
vi.mock('@s4wave/web/hooks/useWorldQuery.js', () => ({
  useWorldQuery: () => ({
    value: h.listError ? null : h.keys,
    loading: false,
    error: h.listError,
    retry: h.listRetry,
  }),
}))

vi.mock('../scene/worker-devices.js', () => ({
  watchDevices: async function* (
    _world: unknown,
    keys: string[],
    signal: AbortSignal,
    read: (key: string, a: unknown) => unknown,
  ) {
    for (;;) {
      yield {
        devices: Object.fromEntries(
          keys.map((k) => [k, read(k, h.avail[k] ?? null)]),
        ),
        reading: false,
      }
      await new Promise<void>((resolve) => {
        const wake = () => {
          h.watchers.delete(wake)
          resolve()
        }
        h.watchers.add(wake)
        signal.addEventListener('abort', wake)
      })
      if (signal.aborted) return
    }
  },
}))

vi.mock('@s4wave/web/hooks/useSessionInfo.js', () => ({
  useSessionInfo: () => ({ peerId: 'peer-me', loading: false }),
}))

vi.mock('@s4wave/web/contexts/resource-contexts.js', async (orig) => ({
  ...(await orig<typeof import('@s4wave/web/contexts/resource-contexts.js')>()),
  SpaceContext: {
    useContext: () => ({
      value: h.space,
      loading: false,
      error: null,
      retry: () => {},
    }),
  },
}))

vi.mock('@s4wave/web/contexts/SessionContext.js', () => ({
  SessionContext: {
    useContext: () => ({
      value: null,
      loading: false,
      error: null,
      retry: () => {},
    }),
  },
}))

import { OSAuthoringContext } from './os-authoring-context.js'
import { OSBuildContext } from './os-build-context.js'
import { OSHostConnectorContext } from './os-host-context.js'
import type { OSHostConnection, OSHostConnector } from './os-host.js'
import { OSHostPicker } from './OSHostPicker.js'
import { OSHostProvider } from './OSHostProvider.js'
import { OSSourcesContext } from './os-sources-context.js'

const worldState: Resource<IWorldState> = {
  value: {} as IWorldState,
  loading: false,
  error: null,
  retry: () => {},
}

function device(label: string, peerId: string): DeviceAvailability {
  return {
    state: DeviceAvailabilityState.ONLINE,
    device: {
      label,
      peerId,
      setupState: DeviceSetupState.DEVICE_SESSION_READY,
      capabilities: [
        {
          id: 'os-host',
          kind: 'os-host',
          state: DeviceCapabilityState.ACTIVE,
          link: { protocolId: 'spacewave/os-services/1/test-space' },
          osHost: {
            spaceId: 'test-space',
            bwrapAvailable: true,
            authoringReady: true,
            sourcesReady: true,
            buildReady: true,
          },
        },
        {
          id: 'forge-worker',
          kind: 'forge-worker',
          state: DeviceCapabilityState.AVAILABLE,
          link: { objectKey: `worker/${label}`, typeId: 'forge/worker' },
        },
      ],
    },
  }
}

// push wakes every Device watch so it reads the fixtures again.
function push() {
  act(() => {
    for (const wake of h.watchers) wake()
  })
}

// Bound says which clients a consumer of the provider sees.
function Bound() {
  const bound = [
    use(OSAuthoringContext) ? 'authoring' : '',
    use(OSSourcesContext) ? 'sources' : '',
    use(OSBuildContext) ? 'build' : '',
  ].filter(Boolean)
  return <output aria-label="bound">{bound.join(' ') || 'none'}</output>
}

let seq = 0
function renderHost(connector: OSHostConnector) {
  seq++
  return render(
    <OSHostConnectorContext value={connector}>
      <OSHostProvider
        workspaceKey={`os/workspace/t${seq}`}
        worldState={worldState}
      >
        <OSHostPicker />
        <Bound />
      </OSHostProvider>
    </OSHostConnectorContext>,
  )
}

// connection is a fake child resource of one host that records disposal.
function connection(key: string, disposed: string[]): OSHostConnection {
  return {
    client: { key } as unknown as OSHostConnection['client'],
    released: false,
    [Symbol.dispose]: () => disposed.push(key),
  }
}

const picker = () => screen.getByRole<HTMLSelectElement>('combobox')
const status = () =>
  within(screen.getByRole('region', { name: 'OS host' })).getByRole('status')
const bound = () => screen.getByLabelText('bound').textContent

afterEach(() => {
  cleanup()
  h.keys = []
  h.listError = null
  h.avail = {}
  h.space = null
  h.watchers.clear()
  h.listRetry.mockReset()
})

describe('OSHostProvider', () => {
  it('binds nothing until a host is chosen', async () => {
    h.keys = ['device/lab', 'device/pi']
    h.avail = {
      'device/lab': device('Lab', 'peer-lab'),
      'device/pi': device('Pi', 'peer-pi'),
    }
    const connector = vi.fn<OSHostConnector>()
    renderHost(connector)
    await waitFor(() => expect(status().textContent).toMatch(/Choose a host/))
    expect(picker().value).toBe('')
    expect(bound()).toBe('none')
    expect(connector).not.toHaveBeenCalled()
  })

  it('links the chosen remote host and releases it on a switch', async () => {
    h.keys = ['device/lab', 'device/pi']
    h.avail = {
      'device/lab': device('Lab', 'peer-lab'),
      'device/pi': device('Pi', 'peer-pi'),
    }
    const disposed: string[] = []
    const connector = vi.fn<OSHostConnector>((_w, key) =>
      Promise.resolve(connection(key, disposed)),
    )
    renderHost(connector)
    await waitFor(() => expect(picker().options.length).toBe(3))

    fireEvent.change(picker(), { target: { value: 'device/lab' } })
    await waitFor(() => expect(bound()).toBe('authoring sources build'))
    expect(status().textContent).toMatch(/Connected/)
    expect(connector).toHaveBeenCalledTimes(1)
    expect(connector.mock.calls[0][1]).toBe('device/lab')

    fireEvent.change(picker(), { target: { value: 'device/pi' } })
    await waitFor(() => expect(connector).toHaveBeenCalledTimes(2))
    expect(connector.mock.calls[1][1]).toBe('device/pi')
    await waitFor(() => expect(disposed).toEqual(['device/lab']))
    await waitFor(() => expect(status().textContent).toMatch(/run on Pi\./))
  })

  it('serves this Device through its own Space without the connector', async () => {
    h.keys = ['device/me']
    h.avail = { 'device/me': device('Workstation', 'peer-me') }
    h.space = { client: {}, released: false }
    const connector = vi.fn<OSHostConnector>()
    renderHost(connector)
    await waitFor(() =>
      expect(picker().options[1].textContent).toBe('Workstation (this Device)'),
    )
    fireEvent.change(picker(), { target: { value: 'device/me' } })
    await waitFor(() => expect(bound()).toBe('authoring sources build'))
    expect(connector).not.toHaveBeenCalled()
  })

  it('keeps an offline host chosen and unbinds its clients', async () => {
    h.keys = ['device/lab', 'device/pi']
    h.avail = {
      'device/lab': device('Lab', 'peer-lab'),
      'device/pi': device('Pi', 'peer-pi'),
    }
    const disposed: string[] = []
    const connector = vi.fn<OSHostConnector>((_w, key) =>
      Promise.resolve(connection(key, disposed)),
    )
    renderHost(connector)
    await waitFor(() => expect(picker().options.length).toBe(3))
    fireEvent.change(picker(), { target: { value: 'device/lab' } })
    await waitFor(() => expect(bound()).toBe('authoring sources build'))

    h.avail['device/lab'] = {
      ...device('Lab', 'peer-lab'),
      state: DeviceAvailabilityState.OFFLINE,
    }
    push()
    await waitFor(() =>
      expect(status().textContent).toMatch(/Host unavailable/),
    )
    expect(status().textContent).toMatch(/Lab is offline\./)
    expect(picker().value).toBe('device/lab')
    expect(bound()).toBe('none')
    await waitFor(() => expect(disposed).toEqual(['device/lab']))
    expect(connector).toHaveBeenCalledTimes(1)
  })

  it('keeps a removed host chosen and names it', async () => {
    h.keys = ['device/lab', 'device/pi']
    h.avail = {
      'device/lab': device('Lab', 'peer-lab'),
      'device/pi': device('Pi', 'peer-pi'),
    }
    const connector = vi.fn<OSHostConnector>((_w, key) =>
      Promise.resolve(connection(key, [])),
    )
    renderHost(connector)
    await waitFor(() => expect(picker().options.length).toBe(3))
    fireEvent.change(picker(), { target: { value: 'device/lab' } })
    await waitFor(() => expect(bound()).toBe('authoring sources build'))

    h.keys = ['device/pi']
    push()
    await waitFor(() => expect(status().textContent).toMatch(/Host removed/))
    expect(picker().value).toBe('device/lab')
    expect(picker().selectedOptions[0].textContent).toBe('device/lab (removed)')
    expect(bound()).toBe('none')
    expect(connector).toHaveBeenCalledTimes(1)
  })

  it('offers Retry when the host refuses and links on success', async () => {
    h.keys = ['device/lab']
    h.avail = { 'device/lab': device('Lab', 'peer-lab') }
    let refuse = true
    const connector = vi.fn<OSHostConnector>((_w, key) =>
      refuse
        ? Promise.reject(new Error('access denied'))
        : Promise.resolve(connection(key, [])),
    )
    renderHost(connector)
    await waitFor(() => expect(picker().options.length).toBe(2))
    fireEvent.change(picker(), { target: { value: 'device/lab' } })
    await waitFor(() => expect(status().textContent).toMatch(/Host refused/))
    expect(status().textContent).toMatch(/Lab refused: access denied/)
    expect(bound()).toBe('none')

    refuse = false
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await waitFor(() => expect(bound()).toBe('authoring sources build'))
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull()
  })

  it('says when the Devices cannot be read and retries the list', async () => {
    h.listError = new Error('denied')
    renderHost(vi.fn<OSHostConnector>())
    await waitFor(() =>
      expect(status().textContent).toMatch(/Could not read Devices/),
    )
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(h.listRetry).toHaveBeenCalledTimes(1)
  })
})
