import React, { type ReactNode } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import {
  act,
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
} from '@testing-library/react'

import {
  DeviceAvailabilityState,
  DeviceCapabilityGrantState,
  DeviceCapabilityLocalState,
  DeviceCapabilityState,
  DeviceCheckoutRootAccess,
  DeviceLinkPathClass,
  DeviceLiveness,
  DeviceSetupState,
  DeviceUpdateState,
  type Device,
} from '@s4wave/sdk/device/device.pb.js'
import {
  CreateTerminalOp,
  TerminalTargetKind,
} from '@s4wave/sdk/terminal/terminal.pb.js'
import { CreateDisplayOp } from '@s4wave/sdk/display/display.pb.js'
import { CreateDisplayOpTypeID } from '@s4wave/sdk/display/display.js'
import { keysWorld } from '@s4wave/web/test/world-query.js'

const h = vi.hoisted(() => ({
  streamRetry: vi.fn(),
  accessCheckoutRoot: vi.fn(),
  applyWorldOp: vi.fn().mockResolvedValue({ seqno: 1n, sysErr: false }),
  deleteObject: vi.fn().mockResolvedValue({ deleted: true }),
  retireDevice: vi.fn().mockResolvedValue({}),
  toastSuccess: vi.fn(),
  toastError: vi.fn(),
  navigateToObjects: vi.fn(),
  objects: [{ objectKey: 'terminal/build-host-terminal-1' }],
}))

let availability = DeviceAvailabilityState.OFFLINE
let linkPathClass = DeviceLinkPathClass.UNKNOWN
let currentState: Device | undefined = {
  peerId: '12D3KooWDevice',
  label: 'Build Host',
  platform: { os: 'linux', arch: 'arm64' },
  daemonVersion: 'test',
  setupState: DeviceSetupState.DEVICE_SESSION_READY,
  updateState: DeviceUpdateState.READY,
  lastStatus: {
    liveness: DeviceLiveness.DEGRADED,
    message: 'network limited',
  },
  capabilities: [
    {
      id: 'filesystem',
      kind: 'filesystem',
      label: 'Files',
      state: DeviceCapabilityState.AVAILABLE,
    },
    {
      id: 'terminal',
      kind: 'remote-shell',
      label: 'Terminal',
      state: DeviceCapabilityState.DISABLED,
      detail: 'disabled by local policy',
    },
    {
      id: 'forge-worker',
      kind: 'forge-worker',
      label: 'Forge Worker',
      state: DeviceCapabilityState.GRANT_BLOCKED,
      detail: 'blocked by Space grant',
    },
    {
      id: 'remote-shell-session',
      kind: 'remote-shell',
      label: 'Shell Session',
      state: DeviceCapabilityState.ACTIVE,
    },
  ],
}

vi.mock('@s4wave/web/hooks/useAccessTypedHandle.js', () => {
  const value = {
    watchDeviceAvailability: vi.fn(),
    accessCheckoutRoot: h.accessCheckoutRoot,
  }
  return {
    useAccessTypedHandle: () => ({
      value,
      loading: false,
      error: null,
      retry: vi.fn(),
    }),
  }
})

vi.mock('@aptre/bldr-sdk/hooks/useStreamingResource.js', () => ({
  useStreamingResource: () => ({
    value: currentState
      ? { device: currentState, state: availability, linkPathClass }
      : undefined,
    loading: false,
    error: null,
    retry: h.streamRetry,
  }),
}))

vi.mock('@s4wave/web/contexts/resource-contexts.js', () => ({
  SessionContext: {
    useContext: () => ({
      value: { retireDevice: h.retireDevice },
      loading: false,
      error: null,
      retry: vi.fn(),
    }),
  },
}))

vi.mock('@s4wave/web/ui/toast.js', () => ({
  toast: {
    success: h.toastSuccess,
    error: h.toastError,
  },
}))

vi.mock('@s4wave/web/contexts/space-container-context.js', () => ({
  SpaceContainerContext: {
    useContext: () => ({
      spaceId: 'space-1',
      spaceWorld: {
        ...keysWorld(() => h.objects.map((obj) => obj.objectKey)),
        applyWorldOp: h.applyWorldOp,
        deleteObject: h.deleteObject,
      },
      navigateToObjects: h.navigateToObjects,
    }),
  },
}))

vi.mock('@s4wave/app/unixfs/UnixFSBrowser.js', () => ({
  UnixFSBrowser: ({
    editing,
    actions,
  }: {
    editing: boolean
    actions: ReactNode
  }) => (
    <>
      {actions}
      {editing && <button type="button">New folder</button>}
    </>
  ),
}))

import { DeviceViewer } from './DeviceViewer.js'
import { CreateTerminalOpTypeID } from '@s4wave/sdk/terminal/terminal_typeid.pb.js'

describe('DeviceViewer', () => {
  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
    currentState = undefined
    availability = DeviceAvailabilityState.OFFLINE
    linkPathClass = DeviceLinkPathClass.UNKNOWN
    h.objects = [{ objectKey: 'terminal/build-host-terminal-1' }]
  })

  it('renders identity, status, and capability inventory', () => {
    render(
      <DeviceViewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: {
              objectKey: 'devices/build-host',
              objectType: 'spacewave/device',
            },
          },
        }}
        worldState={{
          value: null,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    expect(screen.getByText('Build Host')).toBeTruthy()
    expect(screen.getByText('Offline')).toBeTruthy()
    expect(screen.getByText('Set up')).toBeTruthy()
    expect(screen.getByText('Update ready')).toBeTruthy()
    expect(screen.getByText('Last report')).toBeTruthy()
    expect(screen.getByText('network limited')).toBeTruthy()
    // The bar names the platform in plain words rather than raw ids.
    expect(screen.getAllByText('Linux · arm64').length).toBeGreaterThan(0)
    expect(screen.getByTitle('12D3KooWDevice').textContent).toBe(
      '12D3KooWDevice',
    )
    expect(screen.getByRole('button', { name: 'Copy Peer ID' })).toBeTruthy()
    expect(screen.getByText('Files')).toBeTruthy()
    expect(screen.getByText('Available')).toBeTruthy()
    expect(screen.getByText('Terminal')).toBeTruthy()
    expect(screen.getByText('Off')).toBeTruthy()
    expect(screen.getByText('blocked by Space grant')).toBeTruthy()
    expect(screen.getByText('Blocked by Space')).toBeTruthy()
    expect(screen.getByText('Shell Session')).toBeTruthy()
    expect(screen.getByText('In use')).toBeTruthy()
    expect(screen.getByRole('heading', { name: /Capabilities/ })).toBeTruthy()
    expect(screen.getByRole('button', { name: /open terminal/i })).toBeTruthy()
  })

  it('shows the live link path once the Device reports one', () => {
    // An online Device in radio range links directly.
    currentState = {
      peerId: '12D3KooWDevice',
      label: 'Build Host',
      setupState: DeviceSetupState.DEVICE_SESSION_READY,
    }
    availability = DeviceAvailabilityState.ONLINE
    linkPathClass = DeviceLinkPathClass.DIRECT_NEARBY
    const { refresh } = renderDevice()
    expect(screen.getByText('Connected via')).toBeTruthy()
    expect(screen.getByText('Direct nearby')).toBeTruthy()

    // Leaving range while online falls back to the cloud path.
    linkPathClass = DeviceLinkPathClass.CLOUD
    refresh()
    expect(screen.getByText('Cloud')).toBeTruthy()
    expect(screen.queryByText('Direct nearby')).toBeNull()

    // An unknown path hides the Connected via fact instead of guessing.
    linkPathClass = DeviceLinkPathClass.UNKNOWN
    refresh()
    expect(screen.queryByText('Connected via')).toBeNull()
  })

  it('opens the selected checkout root and waits for its Device while offline', () => {
    // Publish one readable folder on an offline Device.
    currentState = {
      peerId: '12D3KooWDevice',
      label: 'Build Host',
      setupState: DeviceSetupState.DEVICE_SESSION_READY,
      capabilities: [
        {
          id: 'project',
          kind: 'filesystem',
          label: 'Project files',
          state: DeviceCapabilityState.ACTIVE,
          link: { protocolId: 'checkout-root/project' },
          checkoutRoot: {
            name: 'Project files',
            access: DeviceCheckoutRootAccess.READ_ONLY,
            readAvailable: true,
          },
        },
      ],
    }
    renderDevice()

    // Browse waits for the Device and offers a way back to its capabilities.
    fireEvent.click(
      screen.getByRole('button', { name: 'Browse Project files' }),
    )
    expect(
      screen.getByText('Device offline. The folder opens when it returns.'),
    ).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Enable editing' })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Back to Device' }))
    expect(
      screen.getByRole('button', { name: 'Browse Project files' }),
    ).toBeTruthy()
  })

  it('keeps editing confirmation when the Device reconnects', async () => {
    // The handle opens with the capability's access while edits wait for consent.
    currentState = {
      peerId: '12D3KooWDevice',
      label: 'Build Host',
      capabilities: [
        {
          id: 'project',
          kind: 'filesystem',
          label: 'Project files',
          state: DeviceCapabilityState.ACTIVE,
          link: { protocolId: 'checkout-root/project' },
          policy: {
            localState: DeviceCapabilityLocalState.ENABLED,
            grantState: DeviceCapabilityGrantState.ALLOWED,
          },
          checkoutRoot: {
            name: 'Project files',
            access: DeviceCheckoutRootAccess.READ_WRITE,
            readAvailable: true,
            writeAvailable: true,
          },
        },
      ],
    }
    const disposeFirstRoot = vi.fn()
    h.accessCheckoutRoot
      .mockResolvedValueOnce({ handle: { [Symbol.dispose]: disposeFirstRoot } })
      .mockResolvedValueOnce({ handle: { [Symbol.dispose]: vi.fn() } })
    availability = DeviceAvailabilityState.ONLINE
    const { refresh } = renderDevice()
    await act(async () => {
      fireEvent.click(
        screen.getByRole('button', { name: 'Browse Project files' }),
      )
    })
    expect(h.accessCheckoutRoot).toHaveBeenCalledWith({
      name: 'Project files',
      write: true,
      abortSignal: expect.any(AbortSignal),
    })
    expect(screen.queryByRole('button', { name: 'New folder' })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Enable editing' }))
    expect(screen.getByRole('button', { name: 'New folder' })).toBeTruthy()

    // A Device watch transition closes the old handle and reopens the next one.
    availability = DeviceAvailabilityState.OFFLINE
    refresh()
    expect(screen.queryByRole('button', { name: 'New folder' })).toBeNull()
    expect(disposeFirstRoot).toHaveBeenCalledOnce()
    availability = DeviceAvailabilityState.ONLINE
    await act(async () => refresh())
    expect(h.accessCheckoutRoot).toHaveBeenCalledTimes(2)
    expect(screen.getByRole('button', { name: 'New folder' })).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Enable editing' })).toBeNull()
  })

  it('creates a Terminal object from effective terminal capability state', async () => {
    currentState = {
      peerId: '12D3KooWDevice',
      label: 'Build Host',
      setupState: DeviceSetupState.DEVICE_SESSION_READY,
      capabilities: [
        {
          id: 'terminal',
          kind: 'remote-shell',
          label: 'Terminal',
          state: DeviceCapabilityState.AVAILABLE,
        },
      ],
    }

    render(
      <DeviceViewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: {
              objectKey: 'devices/build-host',
              objectType: 'spacewave/device',
            },
          },
        }}
        worldState={{
          value: null,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    screen.getByRole('button', { name: /open terminal/i }).click()

    await vi.waitFor(() =>
      expect(h.applyWorldOp).toHaveBeenCalledWith(
        CreateTerminalOpTypeID,
        expect.any(Uint8Array),
        '',
      ),
    )
    const opData: unknown = h.applyWorldOp.mock.calls[0]?.[1]
    if (!(opData instanceof Uint8Array)) {
      throw new Error('expected terminal op bytes')
    }
    const op = CreateTerminalOp.fromBinary(opData)
    expect(op.objectKey).toBe('build-host-terminal-1')
    expect(op.name).toBe('Build Host Terminal')
    expect(op.deviceObjectKey).toBe('devices/build-host')
    expect(op.devicePeerId).toBe('12D3KooWDevice')
    expect(op.targetKind).toBe(TerminalTargetKind.DEVICE)
    expect(op.cols).toBe(80)
    expect(op.rows).toBe(24)
    expect(h.navigateToObjects).toHaveBeenCalledWith(['build-host-terminal-1'])
  })

  it('opens the terminal from its capability row and only selects others', async () => {
    // The device can open a terminal and also lists files.
    currentState = {
      peerId: '12D3KooWDevice',
      label: 'Build Host',
      setupState: DeviceSetupState.DEVICE_SESSION_READY,
      capabilities: [
        {
          id: 'filesystem',
          kind: 'filesystem',
          label: 'Files',
          state: DeviceCapabilityState.AVAILABLE,
        },
        {
          id: 'terminal',
          kind: 'remote-shell',
          label: 'Terminal',
          state: DeviceCapabilityState.AVAILABLE,
        },
      ],
    }
    renderDevice()

    // Opening the Files row selects it and opens nothing.
    const files = screen.getByText('Files').closest('[role="row"]')!
    fireEvent.click(files)
    fireEvent.doubleClick(files)
    expect(files.getAttribute('aria-selected')).toBe('true')

    // Let an open's awaited op build settle before checking nothing ran.
    await act(() => new Promise((resolve) => setTimeout(resolve, 0)))
    expect(h.applyWorldOp).not.toHaveBeenCalled()

    // Opening the Terminal row runs Open Terminal.
    const terminal = screen
      .getAllByText('Terminal')
      .map((el) => el.closest('[role="row"]'))
      .find((row) => row != null)!
    fireEvent.click(terminal)
    fireEvent.doubleClick(terminal)
    await vi.waitFor(() =>
      expect(h.navigateToObjects).toHaveBeenCalledWith([
        'build-host-terminal-1',
      ]),
    )
    expect(h.applyWorldOp).toHaveBeenCalledTimes(1)
  })

  it('creates a Display from its Device capability row', async () => {
    // A Device can publish a live display next to a disabled display row.
    currentState = {
      peerId: '12D3KooWDevice',
      label: 'Build Host',
      capabilities: [
        {
          id: 'flowgraph-node/flowgraphs/desk/display',
          kind: 'display',
          label: 'Desktop',
          state: DeviceCapabilityState.ACTIVE,
        },
        {
          id: 'disabled-display',
          kind: 'display',
          label: 'Disabled display',
          state: DeviceCapabilityState.REJECTED,
        },
      ],
    }
    renderDevice()
    expect(
      screen.queryByRole('button', { name: 'Open Disabled display' }),
    ).toBeNull()

    // Open the capability by its row and await navigation from the create op.
    const opened = Promise.withResolvers<string[]>()
    h.navigateToObjects.mockImplementationOnce(opened.resolve)
    const row = screen.getByText('Desktop').closest('[role="row"]')!
    fireEvent.click(row)
    fireEvent.doubleClick(row)
    const [objectKey] = await opened.promise

    // The new object follows the Device key and capability across re-enrollment.
    const [typename, data] = h.applyWorldOp.mock.calls[0]!
    expect(typename).toBe(CreateDisplayOpTypeID)
    expect(CreateDisplayOp.fromBinary(data)).toMatchObject({
      objectKey,
      name: 'Desktop',
      deviceObjectKey: 'devices/build-host',
      capabilityId: 'flowgraph-node/flowgraphs/desk/display',
    })
    expect(objectKey).toBe('desktop-1')
  })

  it('does not expose Terminal action for disabled terminal capability', () => {
    currentState = {
      peerId: '12D3KooWDevice',
      label: 'Build Host',
      capabilities: [
        {
          id: 'terminal',
          kind: 'remote-shell',
          label: 'Terminal',
          state: DeviceCapabilityState.DISABLED,
        },
      ],
    }

    render(
      <DeviceViewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: {
              objectKey: 'devices/build-host',
              objectType: 'spacewave/device',
            },
          },
        }}
        worldState={{
          value: null,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    expect(screen.queryByRole('button', { name: /open terminal/i })).toBeNull()
  })

  it('retires a Device through its Session', async () => {
    currentState = {
      peerId: '12D3KooWDevice',
      label: 'Build Host',
      setupState: DeviceSetupState.DEVICE_SESSION_READY,
      capabilities: [],
    }
    renderDevice()

    fireEvent.click(screen.getByRole('button', { name: /^retire$/i }))
    expect(screen.getByTestId('device-retire-confirm').textContent).toContain(
      'can no longer reach this Space',
    )
    fireEvent.click(screen.getByRole('button', { name: /confirm retire/i }))

    await waitFor(() =>
      expect(h.toastSuccess).toHaveBeenCalledWith('Device retired'),
    )
    expect(h.retireDevice).toHaveBeenCalledWith({
      resourceId: 'space-1',
      deviceObjectKey: 'devices/build-host',
    })
  })

  it('says why a Device could not be retired and keeps asking', async () => {
    currentState = {
      peerId: '12D3KooWDevice',
      label: 'Build Host',
      setupState: DeviceSetupState.DEVICE_SESSION_READY,
      capabilities: [],
    }
    h.retireDevice.mockRejectedValueOnce(new Error('revoke Device access'))
    renderDevice()

    fireEvent.click(screen.getByRole('button', { name: /^retire$/i }))
    fireEvent.click(screen.getByRole('button', { name: /confirm retire/i }))

    await waitFor(() =>
      expect(h.toastError).toHaveBeenCalledWith(
        'Could not retire the Device: revoke Device access',
      ),
    )
    expect(h.toastSuccess).not.toHaveBeenCalled()
    expect(screen.getByTestId('device-retire-confirm')).toBeTruthy()
  })

  it('hides capability actions on a retired Device and removes it on confirmation', async () => {
    currentState = {
      peerId: '12D3KooWDevice',
      label: 'Build Host',
      setupState: DeviceSetupState.REVOKED,
      capabilities: [
        {
          id: 'terminal',
          kind: 'remote-shell',
          label: 'Terminal',
          state: DeviceCapabilityState.ACTIVE,
        },
      ],
    }
    renderDevice()

    expect(screen.queryByRole('button', { name: /open terminal/i })).toBeNull()
    expect(
      screen
        .getAllByRole('status')
        .some((el) => /This Device is retired/.test(el.textContent ?? '')),
    ).toBe(true)
    expect(screen.getByText('Retired')).toBeTruthy()

    fireEvent.click(screen.getByRole('button', { name: /^remove$/i }))
    expect(screen.getByTestId('device-remove-confirm').textContent).toContain(
      'cannot be undone',
    )
    fireEvent.click(screen.getByRole('button', { name: /confirm remove/i }))

    await waitFor(() =>
      expect(h.deleteObject).toHaveBeenCalledWith('devices/build-host'),
    )
  })

  it("leads the Device's reported error with plain words", () => {
    currentState = {
      peerId: '12D3KooWDevice',
      label: 'Build Host',
      setupState: DeviceSetupState.DEVICE_SESSION_READY,
      lastStatus: { error: 'disk full' },
      capabilities: [],
    }
    renderDevice()

    const notice = screen.getByTestId('device-status-error')
    expect(notice.getAttribute('role')).toBe('alert')
    expect(notice.textContent).toBe('This Device reported a problem: disk full')
  })

  it('names an unreported Device in plain placeholders', () => {
    currentState = { label: 'Bare', capabilities: [] }
    availability = DeviceAvailabilityState.UNKNOWN
    renderDevice()

    expect(screen.getAllByText('Not reported').length).toBeGreaterThan(0)
    expect(screen.getAllByText('Not known yet')).toHaveLength(2)
    expect(screen.getAllByText('Nothing reported yet').length).toBeGreaterThan(
      0,
    )
    expect(
      screen.getByText('This Device has not offered any capabilities yet.'),
    ).toBeTruthy()
  })

  it('offers Retry when the stream ends without a device', () => {
    render(
      <DeviceViewer
        objectInfo={{
          info: {
            case: 'worldObjectInfo',
            value: {
              objectKey: 'devices/build-host',
              objectType: 'spacewave/device',
            },
          },
        }}
        worldState={{
          value: null,
          loading: false,
          error: null,
          retry: vi.fn(),
        }}
      />,
    )

    expect(screen.getByText('The Device returned no details.')).toBeDefined()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(h.streamRetry).toHaveBeenCalledTimes(1)
  })
})

// renderDevice renders the viewer on the build host Device object.
function renderDevice() {
  const view = (
    <DeviceViewer
      objectInfo={{
        info: {
          case: 'worldObjectInfo',
          value: {
            objectKey: 'devices/build-host',
            objectType: 'spacewave/device',
          },
        },
      }}
      worldState={{
        value: null,
        loading: false,
        error: null,
        retry: vi.fn(),
      }}
    />
  )
  const rendered = render(view)
  return {
    ...rendered,
    refresh: () => rendered.rerender(React.cloneElement(view)),
  }
}
